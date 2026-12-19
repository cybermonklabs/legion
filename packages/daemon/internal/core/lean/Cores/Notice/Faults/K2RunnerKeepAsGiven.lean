import Cores.Notice.Cases

/-!
# K2: the runner publishes the core's keep as given, however late it carries the publish out

`KeptWithinBound` reads the step's clock as the publish's time. NoticeCore's runner carries a publish
out later: a failed publish's next attempt waits for its row's backoff, up to `fault.BackoffMost`,
64 s (one second doubled six times, `packages/daemon/internal/fault/fault.go:76-80` on
`origin/infra-3570/notice-core` `d9ea37c8`), after the step that asked it (NoticeCore, 2026-12-19
01:10:42Z, as `runnerKeep` in `Cores/Notice/Spec.lean` records it). So the runner recomputes the
keep at carry-out: the core's KeepFor, or the keep left of the held notice at the carry-out time
where that is less, floored to whole minutes, and no publish under one minute (`noticeKeepAt`,
`packages/daemon/internal/daemon/notice_core.go:66-78`, and `noticeKeepFor`, `:56-64`, on
`origin/infra-3570/notice-core` `d9ea37c8`). `runnerKeep` models that rule, and `RunnerKeepWithin`
states what a carry-out rule must give.

The plant is a runner rule, not a step: `asGiven` publishes the core's KeepFor as given, at
whatever time the runner carries the publish out. Under the deployed limits (`Limits.default`: keep
and lag one hour, grain one minute), a raise to a running role 1 at 0 asks Envoy to keep the notice
for the whole hour, 3,600,000 ms. Carried out at 64,000 ms, the step's time plus `fault.BackoffMost`,
the plant's publish asks for that hour, so Envoy's copy ends at 3,664,000 ms, 64 s past the
notice's first publish plus the keep (3,600,000 ms), and its dead letter can come past the notice's
bound.

- `refutes`: `RunnerKeepWithin asGiven Notice.step` fails, with the model's own step, at that raise
  and that carry-out time.
- `control`: at the same raise and carry-out time, `runnerKeep` asks for 58 minutes (3,536,000 ms
  left, floored to the minute: 3,480,000 ms), no more than the core asked and a whole number of
  minutes, so the copy ends at 3,544,000 ms, within the keep; with under one minute left, at
  3,540,001 ms, it publishes nothing.
- `control_at_step`: carried out at the step's own time, 0, the plant's keep of the whole hour ends
  at 3,600,000 ms, within the keep: the core's own keep is right, and the fault is only the
  runner's, in the delay it adds.
-/

namespace Notice.Faults.K2RunnerKeepAsGiven

open Notice Notice.Cases

/-- The plant's carry-out rule: the core's keep as given, whatever the carry-out time. -/
def asGiven : Limits → Time → Notice → Time → Option Time := fun _ kf _ _ => some kf

/-- Role 1 runs, and the controller runs, under the deployed limits. -/
def before : State := runOf Notice.step Limits.default State.init [ctlUp, role1 up]
def raise : Event := .raise 1 r1 .plain 0

/-- The notice the core holds after the raise: published once at 0, awaiting its answer. -/
def held1 : Notice := ⟨1, r1, .plain, 0, 1, 0, true⟩

/-- `RunnerKeepWithin` fails for `asGiven` at the raise at 0: the step asks for the whole hour, and
carried out at 64 s the plant asks for that hour, so Envoy's copy ends at 3,664,000 ms, past the
notice's first publish plus the keep, 3,600,000 ms. -/
theorem refutes : ¬ RunnerKeepWithin asGiven Notice.step := by
  intro h
  obtain ⟨y, hy, hk⟩ := h Limits.default before raise 1 r1 (.deliver 1 1 1 3_600_000) 3_600_000
    (by unfold Unique; decide) (by decide) (by decide)
  have hheld : find 1 (Notice.step Limits.default before raise).1.notices = some held1 := by
    decide
  rw [hheld] at hy
  obtain rfl := (Option.some.inj hy).symm
  exact absurd (hk 64_000 3_600_000 (by decide) rfl).2.1 (by decide)

/--
info: 'Notice.Faults.K2RunnerKeepAsGiven.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The runner's rule meets the same instance: at the raise at 0 the step asks for the whole hour
and holds the notice published at 0; carried out at 64 s, `runnerKeep` asks for 58 minutes, no more
than the core asked and a whole number of minutes, so Envoy's copy ends at 3,544,000 ms, within the
keep from 0; and at 3,540,001 ms, with under one minute left, it publishes nothing. -/
theorem control : (Notice.step Limits.default before raise).2 = [.deliver 1 1 1 3_600_000] ∧
    find 1 (Notice.step Limits.default before raise).1.notices = some held1 ∧
    runnerKeep Limits.default 3_600_000 held1 64_000 = some 3_480_000 ∧
    3_480_000 ≤ 3_600_000 ∧ 64_000 + 3_480_000 ≤ held1.sent + Limits.default.keep ∧
    3_480_000 % Limits.default.grain = 0 ∧ Limits.default.grain ≤ 3_480_000 ∧
    runnerKeep Limits.default 3_600_000 held1 3_540_001 = none := by
  decide

/--
info: 'Notice.Faults.K2RunnerKeepAsGiven.control' does not depend on any axioms
-/
#guard_msgs in #print axioms control

/-- Carried out at the step's own time, 0, the plant's keep of the whole hour ends at 3,600,000 ms,
the notice's first publish plus the keep: the fault needs the carry-out's delay. -/
theorem control_at_step : asGiven Limits.default 3_600_000 held1 0 = some 3_600_000 ∧
    0 + 3_600_000 ≤ held1.sent + Limits.default.keep ∧
    ¬ 64_000 + 3_600_000 ≤ held1.sent + Limits.default.keep := by
  decide

/--
info: 'Notice.Faults.K2RunnerKeepAsGiven.control_at_step' does not depend on any axioms
-/
#guard_msgs in #print axioms control_at_step

end Notice.Faults.K2RunnerKeepAsGiven
