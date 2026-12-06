# Notes for the pi-legion-build job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `pi-legion-build` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## pi_legion_build: the skills' guard and what it reads

pi-legion-build runs src/skills-guard.test.ts too, so its gate (.github/ci-gates/pi-legion-build.py)
declares what pi_legion's declares for it beside the skills: the daemon's prompts, whose skill://
links the guard resolves, and the Legion guides under docs/site's docs, which it reads. A change to
any of them selects the job, so a skill or prompt change that breaks the guard fails on the pull
request, not first in the merge queue.

