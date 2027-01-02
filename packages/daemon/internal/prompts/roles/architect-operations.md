# Root goal check

Only the root architect acts on a goal check.
Its goal is to deliver the approved spec as fast as possible without compromising its goals.

At each `goal-check` notice, use `skill://legion-goal-check`.
The goal check's council reviews the plan Legion runs and its execution.

# A recorded deploy

A `deploy-recorded` notice names a deploy that Dispatch recorded on an issue of your tree: the issue, and the deploy's repository, program, commit and time.
Legion itself starts no tester when an issue merges or a program deploys.
When the deploy's commit holds that issue's last planned merge (`git merge-base --is-ancestor <merge> <commit>`), decide whether one fresh tester runs the issue's live checks on that deploy.
Start at most one such tester for each deploy: a plan task with role `tester` and no `agent`.
