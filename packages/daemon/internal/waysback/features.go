package waysback

// Feature names the commit that brought the change a procedure of packages/daemon/internal/store
// (a *_way_back.sql file, "The SQL that belongs to no migration" in
// docs/kubernetes/the-ways-back-a-rollback-runs.md) takes back. A procedure applies to a rollback
// when its commit is not an ancestor of the target revision: the target then lacks the change, so
// its daemon cannot read the rows the procedure rewrites or deletes.
//
// The file's own first commit is not that test. Some files were moved into the store package long
// after their change (fee55f80 moved plan_needs, step_variant, followed_topic and check_look out of
// the guide on 2026-12-10, and 14bf4b8d moved deployment_roles out of docs/rollbacks on
// 2026-12-29), so a target can lack the file and still run the change.
type Feature struct {
	File   string
	Commit string
}

// Features holds one entry for each *_way_back.sql of packages/daemon/internal/store. Each commit
// is the one that first wrote the field, wake or kind its procedure takes off (git log -S on the
// daemon's source).
var Features = []Feature{}

// NotRollbackSQL names each other .sql file of packages/daemon/internal/store, which no rollback
// runs, and says what it is.
var NotRollbackSQL = map[string]string{}

func featureOf(file string) (Feature, bool) {
	for _, feature := range Features {
		if feature.File == file {
			return feature, true
		}
	}
	return Feature{}, false
}
