"""Plants one fault at a time in the storage release and requires the named test to fail on it, at the named place."""
import pathlib, subprocess, sys

root = pathlib.Path("packages/daemon/internal")
MIGRATION = "store/migrations/20261230125723_readmitted_approval_step_key.up.sql"
SHARED = "store/migrations/20261229143831_kept_forgotten.up.sql"
ADMIT, DAEMON, STORE = "TestAReadmissionKeepsBothStepsApprovals", "TestBothKeptApprovalsReachTheArchitectOnce", "TestBothApprovalStepsAndTheirWayBackKeepWhatIsOwed"
INVALID = ["SQLSTATE 42601", "SQLSTATE 42703", "SQLSTATE 42883", "SQLSTATE 42P01", "SQLSTATE 42804", "[build failed]", "[setup failed]", "panic: "]
CONTROLS = [
    ("admission stops after its first gate", "admit/admit.go", "approved != nil && approved.Version < gate.LatestVersion &&\n",
     "len(stale) == 0 && approved != nil && approved.Version < gate.LatestVersion &&\n", "admit", ADMIT,
     "approvals owed after the re-admission ="),
    ("the first approval is chosen even where it cannot be told", "workflow/parked_decision.go", "return keptApprovalTold(gates, steps, root.Key, approval)",
     "return true", "daemon", DAEMON, "/the_first_approval_is_withheld"),
    ("a task holds by the versions alone", "store/kept_decisions.go",
     "\t\tand readmitted_approvals.step = named.step and readmitted_approvals.artifact = named.artifact\n", "", "store", STORE,
     "/a_task_holds_and_tells_the_approval_of_its_own_step"),
    ("a task holds without comparing the document", "store/kept_decisions.go", " and readmitted_approvals.artifact = named.artifact\n", "\n", "store", STORE,
     "/a_task_leaves_the_approval_of_a_document_it_does_not_name"),
    ("a told catch-up forgets by the versions alone", "record/store.go", "\t\t\tand step = $5 and readmitted_approvals.artifact = $6`,\n\t\t\ttree, kept.Approved, kept.Latest, row, string",
     "\t\t\tand ($5 <> '' or $6 = '')`,\n\t\t\ttree, kept.Approved, kept.Latest, row, string", "daemon", DAEMON, "the approvals owed are"),
    ("no message queues the next one", "workflow/parked_decision.go",
     "func (e *Engine) CatchUpOnTheNextApproval(ctx context.Context, tx pgx.Tx, tree string, named record.DesignStep, now time.Time) error {\n",
     "func (e *Engine) CatchUpOnTheNextApproval(ctx context.Context, tx pgx.Tx, tree string, named record.DesignStep, now time.Time) error {\n\tif tree != \"\" {\n\t\treturn nil\n\t}\n",
     "daemon", DAEMON, "/one_catch-up_after_the_other"),
    ("a start leaves the next one to a later callback", "workflow/architect_sweep.go", "\treturn e.CatchUpOnTheNextApproval(ctx, tx, root.Tree, kept.Step, e.now())\n",
     "\treturn nil\n", "daemon", DAEMON, "the catch-ups queued with the start name []"),
    ("an unread return leaves no record of what the run owes", "workflow/parked_decision.go",
     "\treturn record.MarkApprovalsOwed(ctx, tx, e.store, root)\n", "\treturn nil\n", "daemon", DAEMON,
     "the approvals recorded as owed by the run after the unread end"),
    ("an admission leaves no record of what the run owes", "admit/admit.go", "\treturn record.MarkApprovalsOwed(ctx, tx, store, root)\n", "\treturn nil\n", "admit", ADMIT,
     "approvals recorded as owed by a run"),
    ("the way back counts the stored rows alone", MIGRATION, "--     union select root, step, artifact, versions, format('the approval of %s that %s told', step, message) from told),\n",
     "--     union select root, step, artifact, versions, format('the approval of %s that %s told', step, message) from told where false),\n", "store", STORE,
     "/the_way_back:_a_row_and_a_told_approval"),
    ("the way back asks for the whole sent key", MIGRATION, "\n--             or starts_with(sent.event_id, gone.part[1] || ':') and sent.processed_at >= now() - interval '7 days')))\n",
     ")))\n", "store", STORE, "/the_way_back:_a_row_and_a_told_approval"),
    ("the way back takes the key of row 12 for one of row 1", MIGRATION, "starts_with(sent.event_id, gone.part[1] || ':')", "starts_with(sent.event_id, gone.part[1])", "store", STORE,
     "/the_way_back:_only_the_key_of_row_12_is_kept,_and_the_message_is_of_row_1"),
    ("the way back ages a bare key out after 7 days", MIGRATION, "\n--             or starts_with(sent.event_id, gone.part[1] || ':') and sent.processed_at >=",
     "\n--             or starts_with(sent.event_id, gone.part[1] || ':')) and (sent.processed_at >=", "store", STORE, "/the_way_back:_a_bare_key_has_no_age_limit"),
    ("the way back reads no queued or pending message", MIGRATION, "--     where (named.step, named.artifact) <> (owed.step, owed.artifact)\n", "--     where false and (named.step, named.artifact) <> (owed.step, owed.artifact)\n",
     "store", STORE, "/the_way_back:_a_pending_task_names_the_other_step_at_the_same_versions"),
    ("an admission leaves no record of an approval that it carries over", "admit/admit.go", "\treturn record.MarkApprovalsOwed(ctx, tx, store, root)\n",
     "\tif len(stale) == 0 {\n\t\treturn nil\n\t}\n\treturn record.MarkApprovalsOwed(ctx, tx, store, root)\n", "admit", ADMIT, "/neither_step_registered_again"),
    ("the migration seeds no record for a stored approval", MIGRATION, "kept join issues root on root.key = kept.issue\n  on conflict do nothing;",
     "kept join issues root on root.key = kept.issue\n  where false on conflict do nothing;", "store", STORE, "the approvals that a run is recorded to owe after the upgrade"),
    ("the way back deletes the records of what a run owed", MIGRATION, "-- delete from schema_version where version = 20261230125723;\n",
     "-- delete from processed_events where source = 'kept-approval-owed';\n-- delete from schema_version where version = 20261230125723;\n", "store", STORE,
     "/both_ways_back_run_as_one,_or_neither_does/the_present_run_owed_both_steps"),
    ("the wider refusal of two owed steps ends after 7 days", SHARED, "where source = 'kept-approval-owed') mark\n",
     "where source = 'kept-approval-owed' and processed_at >= now() - interval '7 days') mark\n", "store", STORE,
     "/both_ways_back_run_as_one,_or_neither_does/the_present_run_owed_both_steps,_and_each_was_read_30_days_ago"),
    ("the ordinary way back refuses what only the wider one must", MIGRATION, "that %s told', step, message) from told),\n",
     "that %s told', step, message) from told\n--     union select split_part(event_id, ' ', 1), split_part(event_id, ' ', 2), '', 'a record', 'a record' from processed_events where source = 'kept-approval-owed'),\n",
     "store", STORE, "/both_ways_back_run_as_one,_or_neither_does/the_present_run_owed_both_steps,_and_each_was_read_30_days_ago"),
    ("the migration leaves the rows of the retired step", MIGRATION, "\ndelete from readmitted_approvals where step = 'decisions';\n", "\n", "store", STORE,
     "approvals of the retired step after the upgrade"),
    ("the migration deletes the criteria's rows with those of the retired step", MIGRATION, "\ndelete from readmitted_approvals where step = 'decisions';\n",
     "\ndelete from readmitted_approvals where step <> 'spec';\n", "store", STORE, "the approvals after the upgrade ="),
    ("a task taken back does not restore its approval", "daemon/kept_task_store.go", "\t\tif retaken {\n", "\t\tif retaken && tree == \"\" {\n", "daemon", DAEMON,
     "/a_newer_task_replaces_the_start_that_a_provider_error_took_back"),
    ("a write of the task alone restores no approval", "daemon/kept_task_store.go",
     "\treturn s.put(ctx, token, d,\n\t\tfunc() error { return s.Store.PutDelivery(ctx, token, d) },\n\t\tfunc(ctx context.Context, tx pgx.Tx) error { return s.st.PutDeliveryTx(ctx, tx, token, d) })\n",
     "\treturn s.Store.PutDelivery(ctx, token, d)\n", "daemon", DAEMON, "/each_write_that_takes_a_task_back/the_task_alone"),
    ("a write of the task with its claim restores no approval", "daemon/kept_task_store.go", "\terr = s.put(ctx, c.Token, d,\n",
     "\tif over, err = s.Store.PutClaimAndDelivery(ctx, c, d); err == nil {\n\t\treturn over, nil\n\t}\n\terr = s.put(ctx, c.Token, d,\n", "daemon", DAEMON,
     "/each_write_that_takes_a_task_back/the_task_with_its_claim"),
    ("the retirement of a replaced task queues nothing", "daemon/kept_task_store.go", "c, deliveryID); err != nil || !released {\n", "c, deliveryID); err != nil || !released || released {\n", "daemon", DAEMON,
     'the architect was told "A person approved version 7 of the Verification document" 0 times after its start was replaced'),
    ("an approval comes back after an admission decided on its step", "workflow/parked_decision.go", "step, run); err != nil || decided {\n", "step, run); err != nil && decided {\n", "daemon", DAEMON,
     "/a_later_admission_decided_on_the_step"),
    ("an approval comes back at an open gate", "workflow/parked_decision.go", "tree, approval) || record.GateOpen(gates[tree][step]) {\n", "tree, approval) {\n", "daemon", DAEMON,
     "/the_step_was_registered_on_the_approved_version"),
    ("an approval comes back whatever the gate says", "workflow/parked_decision.go", "\tif err != nil || !keptApprovalStands(gates, e.cfg.Steps, tree, approval) || record", "\tif err != nil || record", "daemon", DAEMON,
     "/the_step_was_registered_on_another_document"),
    ("an approval put back takes the place of a newer one", "record/store.go", "\t\ton conflict (issue, step) do nothing`,\n", "\t\ton conflict (issue, step) do update set approved_version = excluded.approved_version, latest_version = excluded.latest_version`,\n", "daemon", DAEMON,
     "/a_newer_approval_was_kept"),
    ("the retirement of a replaced task queues a catch-up that names nothing", "workflow/adopt.go",
     "\towed, err := e.dropReplacedKept(ctx, tx, []string{tree})\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn e.CatchUpTheTreesOwed(ctx, tx, owed, e.now())\n",
     "\tdecisions, approvals, err := e.store.UnclaimedKept(ctx, tx, tree)\n\tif err != nil || len(decisions) == 0 && len(approvals) == 0 {\n\t\treturn err\n\t}\n\treturn e.CatchUpTheTreesOwed(ctx, tx, []string{tree}, e.now())\n",
     "daemon", DAEMON, "/a_newer_task_replaces_a_start_whose_approval_cannot_be_told_now"),
    ("the boot gives the supervision no engine", "daemon/daemon.go", "\t\tplan.engine = workflow.engine\n", "", "daemon", DAEMON,
     "/the_store_that_the_daemon_opens_takes_a_task_back"),
    ("the supervision opens the claim store without the wrapper", "daemon/daemon_supervision.go",
     "owingWhatATaskLeaves(recordingOwnerTold(st, record.NewStore()), st, p.engine)", "recordingOwnerTold(st, record.NewStore())", "daemon", DAEMON,
     "/the_store_that_the_daemon_opens_takes_a_task_back"),
    ("the way back compares a message with the stored rows alone", MIGRATION, "--     from owed join named on named.root = owed.root",
     "--     from owed join named on owed.what not like '% told' and named.root = owed.root", "store", STORE,
     "/the_way_back:_a_confirmed_task_names_the_other_step_at_the_versions_of_a_told_approval"),
    ("a start tells an approval that it does not hold", "daemon/workflow_root_tasks.go", "\t\t\tif !held {\n", "\t\t\tif !held && err != nil {\n", "daemon", DAEMON,
     "/a_start_of_an_earlier_run_that_a_provider_error_took_back/a_catch-up_of_the_next_run_told_the_same_approval"),
    ("a start is silent on what it holds for a later run", "daemon/workflow_root_tasks.go", "\t\t\tif !held {\n",
     "\t\t\ttree, err := w.records.Issue(ctx, tx, c.Tree)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\tspent, err := record.ApprovalDecidedSince(ctx, tx, w.records, *tree, stays.Step.OrSpec(), d.Generation)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\tif !held || spent {\n",
     "daemon", DAEMON, "/a_start_of_an_earlier_run_that_a_provider_error_took_back/the_next_run_is_owed_the_same_approval"),
    ("a re-admitted orphan leaves no record of what it is owed", "admit/admit.go", "if err := record.MarkApprovalsOwed(ctx, tx, a.store, stored); err != nil {",
     "if err := error(nil); err != nil {", "admit", ADMIT, "/a_re-admitted_orphan_records_what_it_is_owed"),
    ("a told message forgets its step on any document", "record/store.go", "\t\t\tand step = $5 and readmitted_approvals.artifact = $6`,\n\t\t\ttree, kept.Approved, kept.Latest, row, string",
     "\t\t\tand step = $5 and $6::text is not null`,\n\t\t\ttree, kept.Approved, kept.Latest, row, string", "store", STORE,
     "/a_message_of_one_step_leaves_the_other_step/a_told_message_of_another_document_of_the_step_leaves_it"),
    ("a told message of an earlier run forgets its step on any document", "record/store.go", "and claimed_by = $4 and step = $5 and artifact = $6`",
     "and claimed_by = $4 and step = $5 and $6::text is not null`", "store", STORE,
     "/a_message_of_one_step_leaves_the_other_step/a_told_message_of_an_earlier_run_and_of_another_document_of_the_step_leaves_it"),
    ("a newer approval keeps the claim and the hold of the one it replaces", "record/store.go",
     "latest_version = excluded.latest_version,\n\t\tclaimed_by = null, held_by_claim = null, held_by_delivery = null`", "latest_version = excluded.latest_version`", "store", STORE,
     "/a_message_of_one_step_leaves_the_other_step/a_newer_approval_of_the_step_is_in_no_message"),
    ("the first of two approvals with open gates is dropped alone", "workflow/parked_decision.go",
     "\tfor _, approval := range approvals {\n\t\tif keptApprovalStands(gates, steps, tree, approval) && record.GateOpen(",
     "\tfor _, approval := range approvals[:min(1, len(approvals))] {\n\t\tif keptApprovalStands(gates, steps, tree, approval) && record.GateOpen(", "daemon", DAEMON,
     "/both_gates_open_before_an_approval_is_told"),
    ("a task taken back is judged as of no run", "daemon/kept_task_store.go", "OweRetakenApproval(ctx, tx, tree, d.Generation, approval)",
     "OweRetakenApproval(ctx, tx, tree, 0*d.Generation, approval)", "daemon", DAEMON, "/what_changed_during_the_turn_of_a_start_that_a_provider_error_took_back/nothing"),
    ("a task launch keeps what the start held", "daemon/kept_task_store.go", "if d.TaskLaunch == nil || d.Generation != 0 || len(d.Kept) == 0 {", "if true || d.TaskLaunch == nil {", "daemon", DAEMON,
     "/a_task_launch_that_took_a_start_over_tells_nothing_kept"),
    ("a start that an import marked gives back what it tells", "daemon/kept_task_store.go", "if d.TaskLaunch == nil || d.Generation != 0 || len(", "if d.TaskLaunch == nil || len(", "daemon", DAEMON,
     "/a_start_that_an_import_marked_tells_what_it_holds"),
    ("a launch that is taken back leaves the decisions that an earlier release counted as told", "daemon/kept_task_store.go", "token, d.ID, d.ConfirmedAt.IsZero())", "token, d.ID, false)", "daemon", DAEMON,
     "/a_start_that_an_earlier_release_gave_to_a_task_launch/its_turn_began"),
    ("a launch that is taken back owes again what this release gave back", "store/kept_decisions.go", "\treturn putBackARetakenConfirmation(ctx, tx, token, delivery, told)",
     '''	return putBackARetakenConfirmation(ctx, tx, token, delivery, []byte(`{"decisions":[{"ref":"dispatch://INFRA-12/ask/kept","at":"2026-11-17T09:00:00Z","issue":"LEGION-451","decision":"ask-answered","actor":"user:alice"}]}`))''', "daemon", DAEMON,
     "/a_start_that_an_earlier_release_gave_to_a_task_launch/it_waits"),
    ("a task launch gives back with no catch-up", "daemon/kept_task_store.go", "\t\tif err != nil || !released {\n\t\t\treturn err\n\t\t}\n\t\treturn s.engine.CatchUpOnWhatTheTreeIsOwed(ctx, tx, tree)",
     "\t\tif err != nil || !released || tree != \"\" {\n\t\t\treturn err\n\t\t}\n\t\treturn s.engine.CatchUpOnWhatTheTreeIsOwed(ctx, tx, tree)", "daemon", DAEMON,
     "/a_start_that_an_earlier_release_gave_to_a_task_launch/its_turn_began"),
    *[("the upgrade writes a task's row " + what, MIGRATION, old, new, "store", STORE, "/the_upgrade_gives_a_task_the_approval_that_it_names") for what, old, new in (
        ("for none", "where pending.generation > 0 and pending.confirmed_at is null and", "where false and"),
        ("for a task whose turn began", "where pending.generation > 0 and pending.confirmed_at is null and", "where pending.generation > 0 and"),
        ("whatever a later admission decided", "\n        where source = 'kept-approval-decided') decided\n      where decided.part[1] = root.key", "\n        where source = 'kept-approval-decided') decided\n      where false and decided.part[1] = root.key"),
        ("whatever step an admission decided on", "decided.part[1] = root.key and decided.part[2] = named.step\n", "decided.part[1] = root.key\n"),
        ("though its own run decided", "decided.part[3]::numeric > pending.generation", "decided.part[3]::numeric >= pending.generation"),
        ("for a start that a task launch took over", "where pending.generation > 0 and pending.confirmed_at", "where pending.confirmed_at"),
        ("without its hold", "pending.claim_token, pending.delivery_id\n", "null, null\n"),
        ("for another role", " and holder.role = 'architect' and", " and"))],
    *[("the way back runs over an approval that a task holds and does not tell" + what, MIGRATION, old, new, "store", STORE, "/the_way_back:_a_task" + case) for what, old, new, case in (
        ("", "--     where held.held_by_delivery is not null and", "--     where false and", "_holds_the_approval_and_names_a_decision_alone"),
        (", by its approved version", "--         and pending.kept_decisions->>'approved' = held.approved_version::text\n", "", "_holds_the_approval_and_names_an_older_approval_of_its_document"),
        (", by its latest version", "--         and pending.kept_decisions->>'latest' = held.latest_version::text and", "--         and", "_holds_the_approval_and_names_it_below_another_latest_version"),
        (", of a start that a task launch took over", "held.latest_version::text and pending.generation > 0)", "held.latest_version::text)", "_that_a_task_launch_took_over_holds_the_approval_and_names_it"),
        (", by its delivery", " and pending.delivery_id = held.held_by_delivery\n", "\n", "_that_is_gone_holds_the_approval"))],
    ("the way back leaves out what a done root was told", MIGRATION, "join issues root on root.key = gone.part[2]\n", "join issues root on root.key = gone.part[2] and root.status <> 'done'\n",
     "store", STORE, "/the_way_back:_a_row_and_a_told_approval_of_a_root_that_is_done"),
    ("a confirmation deletes an approval that its task does not name", "daemon/kept_task_store.go", "if !d.ConfirmedAt.IsZero() && claim.IsTreeArchitect(",
     "if false && !d.ConfirmedAt.IsZero() && claim.IsTreeArchitect(", "daemon", DAEMON, "/a_start_of_an_earlier_release_that_holds_an_approval_it_does_not_name"),
    ("a confirmation gives back an approval only where its task names another", "daemon/kept_task_store.go", "\t\t\treturn s.engine.OweUnnamedApproval(",
     "\t\t\tif named.Approved == 0 {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn s.engine.OweUnnamedApproval(", "daemon", DAEMON, "the_start_sent_already:_false"),
    ("an approval that a confirmation gives back is told to nobody", "workflow/parked_decision.go",
     "\tif err != nil || !released {\n\t\treturn err\n\t}\n\treturn e.CatchUpOnWhatTheTreeIsOwed(ctx, tx, tree)", "\t_ = released\n\treturn err", "daemon", DAEMON, "/a_start_of_an_earlier_release_that_holds_an_approval_it_does_not_name"),
    ("a confirmation gives back the approval that its task names", "record/store.go", "is distinct from ($4::text, $5::text, $6::integer, $7::integer)`",
     "is distinct from ($4::text, $5::text, $6::integer, 1 + $7::integer)`", "daemon", DAEMON, "once the start's turn began"),
]

REPLACED = DAEMON + "$/^an_approval_that_a_newer_one_replaced_while_a_start_held_it"
CONTROLS += [
    ("an approval that a newer one replaced is told all the same", "workflow/parked_decision.go", "\t\tStepApprovalStands(gates[tree], step, owed.Artifact, owed.Approved, false)\n",
     "\t\t(StepApprovalStands(gates[tree], step, owed.Artifact, owed.Approved, false) || true)\n", "daemon", REPLACED, "from its start the architect heard"),
    ("a start tells a newer approval and its confirmation gives it back", "record/store.go", "is distinct from ($4::text, $5::text, $6::integer, $7::integer)`",
     "is distinct from ($4::text, $5::text, $6::integer, 1 + $7::integer)`", "daemon", REPLACED, "from both runs the architect heard"),
    ("an admission leaves the approval of a step whose gate is open", "admit/admit.go",
     "\tif err := store.DropReadmittedApprovalOf(ctx, tx, root.Key, decided); err != nil {\n", "\tif err := store.DropReadmittedApprovalOf(ctx, tx, root.Key, decided[:0]); err != nil {\n",
     "daemon", REPLACED, "the approvals owed once the next run was admitted"),
    ("a newer approval does not take the place of the one it replaced", "admit/admit.go",
     "\tfor _, approval := range stale {\n\t\tif err := store.KeepReadmittedApproval(", "\tfor _, approval := range stale {\n\t\tif approval.Approved == 8 {\n\t\t\tcontinue\n\t\t}\n\t\tif err := store.KeepReadmittedApproval(",
     "daemon", REPLACED, "the approvals owed once the next run was admitted"),
]
HOLD = STORE + "$/^a_hold_is_of_one_task_and_one_approval"
WHERE = """where issue = $1 and approved_version = $2 and latest_version = $3 and held_by_claim = $4 and held_by_delivery = $5
		and step = $6 and artifact = $7"""
UNNAMED = """where issue = $1 and held_by_claim = $2 and held_by_delivery = $3
		and (step, artifact, approved_version, latest_version) is distinct from ($4::text, $5::text, $6::integer, $7::integer)"""
def leaves_out(clause, comparison):
    assert clause.count(comparison) == 1, comparison
    return clause.replace(comparison, f"({comparison} or true)")
PARTS = [("root", "issue = $1"), ("approved version", "approved_version = $2"), ("latest version", "latest_version = $3"), ("claim", "held_by_claim = $4"),
    ("delivery", "held_by_delivery = $5"), ("step", "step = $6"), ("document", "artifact = $7")]
for what, head, act in (("the read of a hold", "select exists (select 1 from readmitted_approvals\n\t\t", "read the hold"),
        ("the release of an approval named", "update readmitted_approvals set held_by_claim = null, held_by_delivery = null\n\t\t", "release the approval named")):
    CONTROLS += [(f"{what} leaves out the {part}", "record/store.go", head + WHERE, head + leaves_out(WHERE, comparison), "store", HOLD, f"{act}: the answer is")
        for part, comparison in PARTS]
CONTROLS += [(f"the release of an approval not named leaves out the {part}", "record/store.go", UNNAMED, leaves_out(UNNAMED, comparison), "store", HOLD,
    "release each approval not named: the answer is") for part, comparison in (("root", "issue = $1"), ("claim", "held_by_claim = $2"), ("delivery", "held_by_delivery = $3"))]
CONTROLS += [(f"the release of an approval not named does not compare the {part}", "record/store.go", UNNAMED, UNNAMED.replace(column + ", ", "", 1).replace(", " + column + ")", ")", 1).replace(
    f"{value}, ", "", 1).replace(f", {value})", ")", 1) + f" and ({value} is null or true)", "store", HOLD, "release each approval not named: the answer is")
    for part, column, value in (("step", "step", "$4::text"), ("document", "artifact", "$5::text"), ("approved version", "approved_version", "$6::integer"),
        ("latest version", "latest_version", "$7::integer"))]

CONTROLS += [
    ("a confirmed start that a task launch took over owes its decisions again", "daemon/kept_task_store.go", "token, d.ID, d.ConfirmedAt.IsZero())", "token, d.ID, true)", "daemon", DAEMON,
     "/its_turn_began,_and_the_daemon_writes_it_again"),
    ("a told message forgets without comparing the step", "record/store.go", "\t\t\tand step = $5 and readmitted_approvals.artifact = $6`,\n", "\t\t\tand ($5 <> '' or true) and readmitted_approvals.artifact = $6`,\n", "store", STORE,
     "/a_told_message_forgets_it,_and_neither_names_a_document"),
    ("a told catch-up forgets without comparing the step", "record/store.go", "\t\t\tand step = $5 and readmitted_approvals.artifact = $6`,\n", "\t\t\tand ($5 <> '' or true) and readmitted_approvals.artifact = $6`,\n", "daemon", DAEMON,
     "/one_catch-up_after_the_other,_and_neither_approval_names_a_document"),
    ("a told message of an earlier run forgets without comparing the step", "record/store.go", "and claimed_by = $4 and step = $5 and artifact = $6`", "and claimed_by = $4 and ($5 <> '' or true) and artifact = $6`",
     "store", STORE, "/a_told_message_of_an_earlier_run_forgets_what_it_claims,_and_neither_names_a_document"),
    ("a task holds without comparing the step", "store/kept_decisions.go", "readmitted_approvals.step = named.step and ", "", "store", STORE,
     "/the_criteria,_and_neither_approval_names_a_document"),
    ("a start claims without comparing the step", "record/store.go", "latest_version = $3 and step = $5 and readmitted_approvals.artifact = $6\n\t\t\tand `+string(approvalNameable)",
     "latest_version = $3 and ($5 <> '' or true) and readmitted_approvals.artifact = $6\n\t\t\tand `+string(approvalNameable)", "daemon", DAEMON,
     "/a_start,_then_a_catch-up,_and_neither_approval_names_a_document"),
]

if len(sys.argv) > 1:
    pick = sys.argv[1]
    if pick.startswith("="):
        CONTROLS = [control for control in CONTROLS if pick[1:] in control[0]]
        assert CONTROLS, pick
    else:
        CONTROLS = CONTROLS[:int(pick[1:])] if pick.startswith(":") else CONTROLS[-int(pick):]
failures = 0
for name, file, old, new, package, test, place in CONTROLS:
    path = root / file
    source = path.read_text()
    if source.count(old) != 1:
        print(f"== {name}: the text stands {source.count(old)} times in {file}", flush=True)
        failures += 1
        continue
    path.write_text(source.replace(old, new))
    try:
        run = subprocess.run(["go", "test", f"./internal/{package}", "-run", f"^{test}" + "$" * ("/" not in test), "-count", "1"], cwd="packages/daemon", capture_output=True, text=True)
    finally:
        path.write_text(source)
    output = run.stdout + run.stderr
    failed = [line.strip() for line in output.splitlines() if "--- FAIL" in line or "_test.go:" in line]
    invalid = [word for word in INVALID if word in output]
    caught = run.returncode != 0 and "--- FAIL" in output and any(place in line for line in failed) and not invalid
    failures += not caught
    print(f"== {name}: {'caught' if caught else 'NOT CAUGHT'} by {test} (exit {run.returncode}){', the fault itself is invalid: ' + ', '.join(invalid) if invalid else ''}", flush=True)
    for line in failed[:14] if caught else output.splitlines()[-60:]:
        print("   " + line[:400], flush=True)
print(f"{len(CONTROLS) - failures} of {len(CONTROLS)} controls caught")
sys.exit(failures != 0)
