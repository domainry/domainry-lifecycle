package schema

import "github.com/domainry/domainry-foundation/schemaownership"

const (
	MigrationOwner            = "lifecycle"
	LifecycleCleanupJobsTable = "_lifecycle_cleanup_jobs"
	LifecycleLegalHoldsTable  = "_lifecycle_legal_holds"
)

var tableOwnership = []schemaownership.Table{
	{
		Name: LifecycleCleanupJobsTable, Owner: MigrationOwner, Kind: schemaownership.KindEntity, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionTechnicalTTL, PrimaryKey: []string{"id"},
		EntityIDColumn: "job_id", EntityIDPrefix: "cleanup", BusinessKey: []string{"job_id"},
		BoundedQueryPath: "tenant/job identity and trace-detail resolution, bounded global runnable-job claim ordered by durable runnable time, and tenant status/lease indexes",
		DeletionPolicy:   "active and replayable jobs are retained; terminal job history becomes purge-eligible only after its configured replay and operational retention window",
	},
	{
		Name: LifecycleLegalHoldsTable, Owner: MigrationOwner, Kind: schemaownership.KindEntity, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionLegalAudit, PrimaryKey: []string{"id"},
		EntityIDColumn: "hold_id", EntityIDPrefix: "hold", BusinessKey: []string{"hold_id"},
		BoundedQueryPath: "tenant/hold identity, bounded tenant listing, and exact owner/resource active-hold lookup",
		DeletionPolicy:   "ending a hold records its end time; active holds are never deleted and ended rows remain governed legal evidence until their legal-audit retention permits purge",
	},
}

func SchemaOwnership() []schemaownership.Table {
	return schemaownership.Clone(tableOwnership)
}

func OwnedTables() []string {
	return schemaownership.Names(SchemaOwnership())
}
