# Root goal check

Only the root architect acts on a goal check.

1. **Start three subagents with tools to read the records.** Give each the issue, goal and one lens, not your summary:
   - Critical-path skeptic: Which dependencies really delay delivery? What can run earlier or in parallel?
   - Dropped-work check: What part of the approved spec is missing from the plan?
   - Loop breaker: What repeated work or past shortcut slows delivery? How can the team fix it?
2. **Get independent readings.** Each subagent reads the approved spec, running plan, task records and pull requests. They judge plan structure and execution, not wording. Have each report independently. Then have each respond to the other findings.
3. **Decide and record.** Reread the approved spec and current plan. Decide on one plan change or none. Record the versions, findings, decision and reason in `goal-check.md` on the root issue. List the next required results. For each hold on work, record its evidence, when it started and who owns it.
