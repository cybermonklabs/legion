package waysback

// Feature names the commit that brought the change a procedure of packages/daemon/internal/store
// (a *_way_back.sql file) takes back. A procedure applies to a rollback
// when its commit is not an ancestor of the target revision: the target then lacks the change, so
// its daemon cannot read the rows the procedure rewrites or deletes.
//
// The file's own first commit is not that test. Some files were moved into the store package long
// after their change (fee55f80 moved plan_needs, step_variant, followed_topic and check_look out of
// the rollback guide on 2026-12-10, and 14bf4b8d moved deployment_roles out of docs/rollbacks on
// 2026-12-29), so a target can lack the file and still run the change.
type Feature struct {
	File   string
	Commit string
}

// Features holds one entry for each *_way_back.sql of packages/daemon/internal/store. Each commit
// is the one that first wrote the field, wake or kind its procedure takes off (git log -S on the
// daemon's source).
var Features = []Feature{
	// record.OutboxKindAttestationRecord and the plan's attesters (#11152).
	{"attestation_record_way_back.sql", "d8f05db0dd7a080751b4d9e19494a9721a325d85"},
	// The cycle field of a row of blocked in the controller's tick notice (#11180).
	{"blocked_cycle_way_back.sql", "29e6e8edaeacf3d867c0ef534983bc3094f9616b"},
	// The explicit checkOpenedAt of a check report, which names its check (#5463).
	{"check_look_way_back.sql", "dce3114eb7a70d01db7181d9033ac4cee23e4252"},
	// record.CloseLook, the close request a newer write of its issue dropped, kept only to look (#16804).
	{"close_look_way_back.sql", "5af3e1645beaf45b7ca6546a539f3e99e1b31fe5"},
	// The roles of a deployment and migration 20261130141605_deployment_roles (#6515).
	{"deployment_roles_way_back.sql", "368db2506ea1058921fad1a634b8cddb1e0335a7"},
	// stateevent.FieldDesignGate (#10057).
	{"design_gate_states_way_back.sql", "3890dbbe4143ef679d706c9038fa30f0ac3471ef"},
	// record.SuperviseRequest.FirstMessage (#8874).
	{"first_message_way_back.sql", "f70e66631bc1efff00456172687cc96aa2fc97c4"},
	// The followed_topic wake of a released role (#6686).
	{"followed_topic_way_back.sql", "642a191fc619ad1c493376934a459c5f5c94a8f5"},
	// stateevent.FieldGeneration (#11633).
	{"generation_way_back.sql", "2f32bb827b3b2fb5e24eedeca618163c37b103e3"},
	// The needs of each task of a plan record (#4948).
	{"plan_needs_way_back.sql", "55a864483a4e1eaa0902528ea4bda0b572d6ea79"},
	// The stacked_carry_read kind, retired since (#11337).
	{"stacked_carry_read_way_back.sql", "9452a310dcc95845034f57a451e81e75e8398b60"},
	// The stalledMerges key of the controller's tick, retired since (#11819).
	{"stalled_merge_way_back.sql", "4be63c139c83c52190369e59bdbe8fc3cbf07eb0"},
	// The experiment and variant of a step record (#5014).
	{"step_variant_way_back.sql", "0986c960d9e627b56d7058d1eeda06eb19683569"},
	// record.TodoHeldAt, the held todo wake (#8456).
	{"todo_wake_way_back.sql", "2de1253f1ada00829117374aa69831489901dba4"},
	// The tree-stalled notice to a root's architect, a notice row where it was a controller notice (#18644).
	{"tree_stalled_notice_way_back.sql", "962dd2e09855d82e0991647a08ebf1f37eaadf72"},
}

// NotRollbackSQL names each other .sql file of packages/daemon/internal/store, which no rollback
// runs, and says what it is.
var NotRollbackSQL = map[string]string{
	"obsolete_holds_precheck.sql": "the read-only check an operator runs before an upgrade past 20261223231252_obsolete_holds",
}

func featureOf(file string) (Feature, bool) {
	for _, feature := range Features {
		if feature.File == file {
			return feature, true
		}
	}
	return Feature{}, false
}
