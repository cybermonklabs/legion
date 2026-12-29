# Diagnose the third round

1. **Find the root cause.** Weigh what every round found.
   State the architectural problem the findings come from.
   Recommend what the planner, tester and reviewer should put in the new plan to fix that cause instead of patching each finding.

2. **Suggest a split if part of the work cannot finish in this pull request.** Suggest moving that part to another pull request of the same team.
   Keep the requirements that part covers unless the person approves a spec version that changes them.

3. **Call out spec changes separately.** A finding that changes what the spec requires or what a check proves is a spec change for the person.
   A spec change does not replace the new plan.
