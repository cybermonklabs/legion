import Cores.Codec
import Cores.Workflow.Types

/-!
# `Workflow` codec: the encoding and marks of the workflow types

Each structure is its fields in the order `types.go` declares them, as Go's
`internal/core/workflow/leancopy` writes and reads them. Each instance's law is a theorem by name,
which the Go test of the same name checks for its axioms. A reader builds its record with `⟨…⟩`,
since Lean parses a field-name record `{ a, b }` broken over lines as a set.
-/

namespace Workflow

open Codec

instance : Wire PullRequest where
  put x rest := Wire.put x.state <| Wire.put x.head rest
  get bs := do
    let (state, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    pure (⟨state, head⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire LineStep where
  put x rest := Wire.put x.phase <| Wire.put x.role <| Wire.put x.claim <| Wire.put x.implements rest
  get bs := do
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (implements, bs) ← Wire.get (α := Bool) bs
    pure (⟨phase, role, claim, implements⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Task where
  put x rest := Wire.put x.id <| Wire.put x.line <| Wire.put x.at <| Wire.put x.state <|
    Wire.put x.stoppedReason <| Wire.put x.pass rest
  get bs := do
    let (id, bs) ← Wire.get (α := String) bs
    let (line, bs) ← Wire.get (α := List LineStep) bs
    let (at_, bs) ← Wire.get (α := Int64) bs
    let (state, bs) ← Wire.get (α := TaskState) bs
    let (stoppedReason, bs) ← Wire.get (α := String) bs
    let (pass, bs) ← Wire.get (α := Int64) bs
    pure (⟨id, line, at_, state, stoppedReason, pass⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Run where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.role <| Wire.put x.claim <|
    Wire.put x.entry <| Wire.put x.movedBack <| Wire.put x.given rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (movedBack, bs) ← Wire.get (α := Bool) bs
    let (given, bs) ← Wire.get (α := Bool) bs
    pure (⟨task, place, role, claim, entry, movedBack, given⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Row where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.role <| Wire.put x.claim <|
    Wire.put x.commit <| Wire.put x.verdict <| Wire.put x.summary <| Wire.put x.record <|
    Wire.put x.version <| Wire.put x.report <| Wire.put x.session <| Wire.put x.completed <|
    Wire.put x.failedTasks <| Wire.put x.decision <| Wire.put x.decisionHead <| Wire.put x.rating <|
    Wire.put x.reason rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (commit, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (record, bs) ← Wire.get (α := String) bs
    let (version, bs) ← Wire.get (α := Int64) bs
    let (report, bs) ← Wire.get (α := String) bs
    let (session, bs) ← Wire.get (α := String) bs
    let (completed, bs) ← Wire.get (α := Core.Time) bs
    let (failedTasks, bs) ← Wire.get (α := List String) bs
    let (decision, bs) ← Wire.get (α := String) bs
    let (decisionHead, bs) ← Wire.get (α := String) bs
    let (rating, bs) ← Wire.get (α := Int64) bs
    let (reason, bs) ← Wire.get (α := String) bs
    pure (⟨task, place, role, claim, commit, verdict, summary, record, version, report, session,
      completed, failedTasks, decision, decisionHead, rating, reason⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Applied where
  put x rest := Wire.put x.key <| Wire.put x.report rest
  get bs := do
    let (key, bs) ← Wire.get (α := String) bs
    let (report, bs) ← Wire.get (α := String) bs
    pure (⟨key, report⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Owed where
  put x rest := Wire.put x.effect <| Wire.put x.claim <| Wire.put x.task <| Wire.put x.place <|
    Wire.put x.role <| Wire.put x.entry rest
  get bs := do
    let (effect, bs) ← Wire.get (α := Core.EffectID) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    pure (⟨effect, claim, task, place, role, entry⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire State where
  put x rest := Wire.put x.issue <| Wire.put x.tree <| Wire.put x.generation <| Wire.put x.owner <|
    Wire.put x.lingers <| Wire.put x.mergerOwed <| Wire.put x.attests <| Wire.put x.pullRequest <|
    Wire.put x.movedAt <| Wire.put x.tasks <| Wire.put x.runs <| Wire.put x.rows <|
    Wire.put x.applied <| Wire.put x.owed <| Wire.put x.lastEffect rest
  get bs := do
    let (issue, bs) ← Wire.get (α := String) bs
    let (tree, bs) ← Wire.get (α := String) bs
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (owner, bs) ← Wire.get (α := String) bs
    let (lingers, bs) ← Wire.get (α := Bool) bs
    let (mergerOwed, bs) ← Wire.get (α := Bool) bs
    let (attests, bs) ← Wire.get (α := Bool) bs
    let (pullRequest, bs) ← Wire.get (α := PullRequest) bs
    let (movedAt, bs) ← Wire.get (α := Core.Time) bs
    let (tasks, bs) ← Wire.get (α := List Task) bs
    let (runs, bs) ← Wire.get (α := List Run) bs
    let (rows, bs) ← Wire.get (α := List Row) bs
    let (applied, bs) ← Wire.get (α := List Applied) bs
    let (owed, bs) ← Wire.get (α := List Owed) bs
    let (lastEffect, bs) ← Wire.get (α := Core.EffectID) bs
    pure (⟨issue, tree, generation, owner, lingers, mergerOwed, attests, pullRequest, movedAt, tasks,
      runs, rows, applied, owed, lastEffect⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Report where
  put x rest := Wire.put x.key <| Wire.put x.claim <| Wire.put x.role <| Wire.put x.task <|
    Wire.put x.generation <| Wire.put x.serving <| Wire.put x.entry <| Wire.put x.commit <|
    Wire.put x.verdict <| Wire.put x.summary <| Wire.put x.returnTo <| Wire.put x.failedTasks <|
    Wire.put x.body <| Wire.put x.write <| Wire.put x.record <| Wire.put x.version <|
    Wire.put x.session <| Wire.put x.gitHubUnread <| Wire.put x.rating <| Wire.put x.reason <|
    Wire.put x.mustRate rest
  get bs := do
    let (key, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (serving, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (commit, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (returnTo, bs) ← Wire.get (α := Int64) bs
    let (failedTasks, bs) ← Wire.get (α := List String) bs
    let (body, bs) ← Wire.get (α := String) bs
    let (write, bs) ← Wire.get (α := Write) bs
    let (record, bs) ← Wire.get (α := String) bs
    let (version, bs) ← Wire.get (α := Int64) bs
    let (session, bs) ← Wire.get (α := String) bs
    let (gitHubUnread, bs) ← Wire.get (α := Bool) bs
    let (rating, bs) ← Wire.get (α := Int64) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (mustRate, bs) ← Wire.get (α := Bool) bs
    pure (⟨key, claim, role, task, generation, serving, entry, commit, verdict, summary, returnTo,
      failedTasks, body, write, record, version, session, gitHubUnread, rating, reason, mustRate⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkPoint where
  put x rest := Wire.put x.kind <| Wire.put x.subject <| Wire.put x.episode rest
  get bs := do
    let (kind, bs) ← Wire.get (α := String) bs
    let (subject, bs) ← Wire.get (α := String) bs
    let (episode, bs) ← Wire.get (α := Int64) bs
    pure (⟨kind, subject, episode⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Event where
  put x rest := Wire.put x.kind <| Wire.put x.at <| Wire.put x.report <| Wire.put x.effect <|
    Wire.put x.point rest
  get bs := do
    let (kind, bs) ← Wire.get (α := EventKind) bs
    let (at_, bs) ← Wire.get (α := Core.Time) bs
    let (report, bs) ← Wire.get (α := Report) bs
    let (effect, bs) ← Wire.get (α := Core.EffectID) bs
    let (point, bs) ← Wire.get (α := WorkPoint) bs
    pure (⟨kind, at_, report, effect, point⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Handoff where
  put x rest := Wire.put x.word <| Wire.put x.version <| Wire.put x.role <| Wire.put x.session <|
    Wire.put x.head <| Wire.put x.verdict <| Wire.put x.summary <| Wire.put x.body rest
  get bs := do
    let (word, bs) ← Wire.get (α := String) bs
    let (version, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (session, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (body, bs) ← Wire.get (α := String) bs
    pure (⟨word, version, role, session, head, verdict, summary, body⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Owe where
  put x rest := Wire.put x.claim <| Wire.put x.role <| Wire.put x.task <| Wire.put x.place <|
    Wire.put x.phase <| Wire.put x.entry <| Wire.put x.movedBack <| Wire.put x.report rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (movedBack, bs) ← Wire.get (α := Bool) bs
    let (report, bs) ← Wire.get (α := Handoff) bs
    pure (⟨claim, role, task, place, phase, entry, movedBack, report⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Notice where
  put x rest := Wire.put x.to <| Wire.put x.kind <| Wire.put x.task <| Wire.put x.place <|
    Wire.put x.why <| Wire.put x.role <| Wire.put x.phase <| Wire.put x.summary <|
    Wire.put x.verdict rest
  get bs := do
    let (to, bs) ← Wire.get (α := String) bs
    let (kind, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (why, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    pure (⟨to, kind, task, place, why, role, phase, summary, verdict⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Refusal where
  put x rest := Wire.put x.status <| Wire.put x.code <| Wire.put x.words rest
  get bs := do
    let (status, bs) ← Wire.get (α := Int64) bs
    let (code, bs) ← Wire.get (α := String) bs
    let (words, bs) ← Wire.get (α := String) bs
    pure (⟨status, code, words⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Effect where
  put x rest := Wire.put x.id <| Wire.put x.kind <| Wire.put x.owe <| Wire.put x.notice <|
    Wire.put x.refuse <| Wire.put x.open <| Wire.put x.close <| Wire.put x.moot rest
  get bs := do
    let (id, bs) ← Wire.get (α := Core.EffectID) bs
    let (kind, bs) ← Wire.get (α := EffectKind) bs
    let (owe, bs) ← Wire.get (α := Owe) bs
    let (notice, bs) ← Wire.get (α := Notice) bs
    let (refuse, bs) ← Wire.get (α := Refusal) bs
    let (o, bs) ← Wire.get (α := Core.Open) bs
    let (close, bs) ← Wire.get (α := Core.Close) bs
    let (moot, bs) ← Wire.get (α := Core.Moot) bs
    pure (⟨id, kind, owe, notice, refuse, o, close, moot⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-! ## Each instance's law, by name -/

theorem state_get_put (v : State) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem pullRequest_get_put (v : PullRequest) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem task_get_put (v : Task) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem lineStep_get_put (v : LineStep) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem run_get_put (v : Run) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem row_get_put (v : Row) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem applied_get_put (v : Applied) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem owed_get_put (v : Owed) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem event_get_put (v : Event) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem report_get_put (v : Report) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem effect_get_put (v : Effect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem owe_get_put (v : Owe) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem handoff_get_put (v : Handoff) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem notice_get_put (v : Notice) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem refusal_get_put (v : Refusal) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem workPoint_get_put (v : WorkPoint) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

/-! ## Marks: a record at place `p` marks its field `j` at place `p + j` -/

instance : Mark PullRequest where
  mark p x := ⟨Mark.mark (p + 1) x.state, Mark.mark (p + 2) x.head⟩

instance : Mark LineStep where
  mark p x := ⟨Mark.mark (p + 1) x.phase, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.claim,
    Mark.mark (p + 4) x.implements⟩

instance : Mark Task where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.line, Mark.mark (p + 3) x.at,
    Mark.mark (p + 4) x.state, Mark.mark (p + 5) x.stoppedReason, Mark.mark (p + 6) x.pass⟩

instance : Mark Run where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.claim, Mark.mark (p + 5) x.entry, Mark.mark (p + 6) x.movedBack,
    Mark.mark (p + 7) x.given⟩

instance : Mark Row where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.claim, Mark.mark (p + 5) x.commit, Mark.mark (p + 6) x.verdict,
    Mark.mark (p + 7) x.summary, Mark.mark (p + 8) x.record, Mark.mark (p + 9) x.version,
    Mark.mark (p + 10) x.report, Mark.mark (p + 11) x.session, Mark.mark (p + 12) x.completed,
    Mark.mark (p + 13) x.failedTasks, Mark.mark (p + 14) x.decision, Mark.mark (p + 15) x.decisionHead,
    Mark.mark (p + 16) x.rating, Mark.mark (p + 17) x.reason⟩

instance : Mark Applied where
  mark p x := ⟨Mark.mark (p + 1) x.key, Mark.mark (p + 2) x.report⟩

instance : Mark Owed where
  mark p x := ⟨Mark.mark (p + 1) x.effect, Mark.mark (p + 2) x.claim, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.place, Mark.mark (p + 5) x.role, Mark.mark (p + 6) x.entry⟩

instance : Mark State where
  mark p x := ⟨Mark.mark (p + 1) x.issue, Mark.mark (p + 2) x.tree, Mark.mark (p + 3) x.generation,
    Mark.mark (p + 4) x.owner, Mark.mark (p + 5) x.lingers, Mark.mark (p + 6) x.mergerOwed,
    Mark.mark (p + 7) x.attests, Mark.mark (p + 8) x.pullRequest, Mark.mark (p + 9) x.movedAt,
    Mark.mark (p + 10) x.tasks, Mark.mark (p + 11) x.runs, Mark.mark (p + 12) x.rows,
    Mark.mark (p + 13) x.applied, Mark.mark (p + 14) x.owed, Mark.mark (p + 15) x.lastEffect⟩

instance : Mark Report where
  mark p x := ⟨Mark.mark (p + 1) x.key, Mark.mark (p + 2) x.claim, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.task, Mark.mark (p + 5) x.generation, Mark.mark (p + 6) x.serving,
    Mark.mark (p + 7) x.entry, Mark.mark (p + 8) x.commit, Mark.mark (p + 9) x.verdict,
    Mark.mark (p + 10) x.summary, Mark.mark (p + 11) x.returnTo, Mark.mark (p + 12) x.failedTasks,
    Mark.mark (p + 13) x.body, Mark.mark (p + 14) x.write, Mark.mark (p + 15) x.record,
    Mark.mark (p + 16) x.version, Mark.mark (p + 17) x.session, Mark.mark (p + 18) x.gitHubUnread,
    Mark.mark (p + 19) x.rating, Mark.mark (p + 20) x.reason, Mark.mark (p + 21) x.mustRate⟩

instance : Mark WorkPoint where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.subject, Mark.mark (p + 3) x.episode⟩

instance : Mark Event where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.at, Mark.mark (p + 3) x.report,
    Mark.mark (p + 4) x.effect, Mark.mark (p + 5) x.point⟩

instance : Mark Handoff where
  mark p x := ⟨Mark.mark (p + 1) x.word, Mark.mark (p + 2) x.version, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.session, Mark.mark (p + 5) x.head, Mark.mark (p + 6) x.verdict,
    Mark.mark (p + 7) x.summary, Mark.mark (p + 8) x.body⟩

instance : Mark Owe where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.place, Mark.mark (p + 5) x.phase, Mark.mark (p + 6) x.entry,
    Mark.mark (p + 7) x.movedBack, Mark.mark (p + 8) x.report⟩

instance : Mark Notice where
  mark p x := ⟨Mark.mark (p + 1) x.to, Mark.mark (p + 2) x.kind, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.place, Mark.mark (p + 5) x.why, Mark.mark (p + 6) x.role,
    Mark.mark (p + 7) x.phase, Mark.mark (p + 8) x.summary, Mark.mark (p + 9) x.verdict⟩

instance : Mark Refusal where
  mark p x := ⟨Mark.mark (p + 1) x.status, Mark.mark (p + 2) x.code, Mark.mark (p + 3) x.words⟩

instance : Mark Effect where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.kind, Mark.mark (p + 3) x.owe,
    Mark.mark (p + 4) x.notice, Mark.mark (p + 5) x.refuse, Mark.mark (p + 6) x.open,
    Mark.mark (p + 7) x.close, Mark.mark (p + 8) x.moot⟩

/-! ## The axioms check: `lake build` fails when a law rests on any other axiom -/

/-- info: 'Workflow.state_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms state_get_put
/-- info: 'Workflow.pullRequest_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequest_get_put
/-- info: 'Workflow.task_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms task_get_put
/-- info: 'Workflow.lineStep_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lineStep_get_put
/-- info: 'Workflow.run_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_get_put
/-- info: 'Workflow.row_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms row_get_put
/-- info: 'Workflow.applied_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms applied_get_put
/-- info: 'Workflow.owed_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_get_put
/-- info: 'Workflow.event_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms event_get_put
/-- info: 'Workflow.report_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_get_put
/-- info: 'Workflow.effect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_get_put
/-- info: 'Workflow.owe_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owe_get_put
/-- info: 'Workflow.handoff_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_get_put
/-- info: 'Workflow.notice_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notice_get_put
/-- info: 'Workflow.refusal_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refusal_get_put
/-- info: 'Workflow.workPoint_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workPoint_get_put

end Workflow
