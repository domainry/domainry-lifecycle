package monitoringmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/domainry/domainry-foundation/requestcontext"
	"github.com/domainry/domainry-foundation/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	LifecycleCleanupEnqueueOperation = "lifecycle.cleanup.enqueue"
	LifecycleCleanupProcessOperation = "lifecycle.cleanup.process"
)

var lifecycleTraceErrorCodePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type CleanupTraceWork struct {
	ExecutionID  string
	TraceContext string
	Attempt      int
	DueAt        time.Time
}

type CleanupTraceSource interface {
	LifecycleCleanupTraceWork(context.Context, string, string, int64) (CleanupTraceWork, error)
}

func CleanupContentReference(executionID string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(executionID)))
	return "cleanup:" + hex.EncodeToString(digest[:])
}

func CaptureCleanupTraceContext(ctx context.Context, executionID string) (string, error) {
	ctx = requestcontext.WithOwnerExecutionID(ctx, strings.TrimSpace(executionID))
	payload, err := json.Marshal(telemetry.CaptureAsyncLink(ctx))
	if err != nil {
		return "", err
	}
	return string(payload), nil
}

func parseCleanupTraceContext(raw string) telemetry.AsyncLink {
	var payload map[string]any
	if strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), &payload) != nil {
		return telemetry.AsyncLink{}
	}
	return telemetry.ParseAsyncLink(payload)
}

func StartCleanupProducerSpan(ctx context.Context, executionID string) (context.Context, trace.Span) {
	executionID = strings.TrimSpace(executionID)
	ctx = requestcontext.WithOwnerExecutionID(ctx, executionID)
	return otel.Tracer("github.com/domainry/domainry-lifecycle/cleanup").Start(ctx, LifecycleCleanupEnqueueOperation,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("domainry.owner", "lifecycle"),
			attribute.String("domainry.module", "lifecycle"),
			attribute.String("domainry.operation.key", LifecycleCleanupEnqueueOperation),
			attribute.String("domainry.operation.kind", "enqueue"),
			attribute.String("domainry.span.kind", "lifecycle"),
			attribute.String("domainry.execution_id", executionID),
			attribute.String("domainry.content.reference", CleanupContentReference(executionID)),
		),
	)
}

func StartCleanupConsumerSpan(ctx context.Context, work CleanupTraceWork) (context.Context, trace.Span) {
	link := parseCleanupTraceContext(work.TraceContext)
	if link.OwnerExecutionID == "" {
		link.OwnerExecutionID = strings.TrimSpace(work.ExecutionID)
	}
	wait := time.Duration(0)
	if !work.DueAt.IsZero() {
		wait = time.Since(work.DueAt)
		if wait < 0 {
			wait = 0
		}
	}
	return telemetry.StartAsyncSpan(ctx, "github.com/domainry/domainry-lifecycle/cleanup", LifecycleCleanupProcessOperation, link,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("domainry.owner", "lifecycle"),
			attribute.String("domainry.module", "lifecycle"),
			attribute.String("domainry.operation.key", LifecycleCleanupProcessOperation),
			attribute.String("domainry.operation.kind", "execute"),
			attribute.String("domainry.span.kind", "lifecycle"),
			attribute.String("domainry.execution_id", work.ExecutionID),
			attribute.String("domainry.content.reference", CleanupContentReference(work.ExecutionID)),
			attribute.Int("domainry.attempt", work.Attempt),
			attribute.Float64("domainry.queue.wait_ms", float64(wait)/float64(time.Millisecond)),
		),
	)
}

func FinishCleanupSpan(span trace.Span, outcome string, err error) {
	if span == nil {
		return
	}
	outcome = strings.TrimSpace(outcome)
	if outcome == "" {
		outcome = "completed"
	}
	if err != nil {
		code := CleanupTraceErrorCode(err)
		outcome = "error"
		span.SetStatus(codes.Error, code)
		span.SetAttributes(
			attribute.String("domainry.error.code", code),
			attribute.String("domainry.error.kind", "lifecycle_cleanup"),
		)
	}
	span.SetAttributes(attribute.String("domainry.outcome", outcome))
	span.End()
}

func CleanupTraceErrorCode(err error) string {
	const fallback = "lifecycle.cleanup_failed"
	if err == nil {
		return fallback
	}
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		candidate := strings.TrimSpace(coded.ErrorCode())
		if lifecycleTraceErrorCodePattern.MatchString(candidate) {
			return candidate
		}
	}
	return fallback
}
