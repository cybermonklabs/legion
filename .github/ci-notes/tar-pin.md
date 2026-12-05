# Notes for the tar pin report's workflow

The derivations of `.github/workflows/tar-pin.yaml`, which points into this file. Each `# why:`
line of that workflow names the section below that holds what its job rests on. In the text here,
"the workflow" is `.github/workflows/tar-pin.yaml`, and "the script" is `scripts/e2e/tar-pin.sh`.

## The job's budget

The budget is a hang guard and decides no verdict: the script's verdict is what it prints, and the
budget only ends a run that will not end by itself, such as a docker pull or an apt-get update
that hangs. It is set from the eleven runs of the script on a GitHub-hosted ubuntu-24.04 runner
before the workflow existed, each a workflow_dispatch of one of the two branches below, from
2026-12-01T16:10Z to 2026-12-02T11:01Z, read on 2026-12-02 with
`gh run view <run> --repo cybermonklabs/legion --json jobs`. Each ran in a job that also started a
PostgreSQL service and set up Go, neither of which the script needs, so each measured job did more
than the workflow's does. "Job" is the job's start to its end, and "script" is the step that ran
the script, each as GitHub records it to the second. The three runs that failed are of the branch
legion/INFRA-7184-control-old-pin, and they ended in about the time the others did.

| run | branch | job | script | conclusion |
|:---|:---|---:|---:|:---|
| 46685542027 | legion/INFRA-7184 | 67 s | 22 s | success |
| 46687325968 | legion/INFRA-7184-control-old-pin | 67 s | 26 s | failure |
| 46696862886 | legion/INFRA-7184 | 78 s | 25 s | success |
| 46697018041 | legion/INFRA-7184-control-old-pin | 67 s | 23 s | failure |
| 46699519122 | legion/INFRA-7184 | 69 s | 26 s | success |
| 46735200298 | legion/INFRA-7184 | 82 s | 26 s | success |
| 46778861951 | legion/INFRA-7184 | 77 s | 30 s | success |
| 46779003919 | legion/INFRA-7184-control-old-pin | 76 s | 28 s | failure |
| 46802045627 | legion/INFRA-7184 | 49 s | 20 s | success |
| 46807596672 | legion/INFRA-7184 | 73 s | 24 s | success |
| 46866113699 | legion/INFRA-7184 | 102 s | 55 s | success |

The slowest job took 102 s, which is 2 whole minutes rounded up, and the budget is five times
that, 10 minutes. The factor of five rests on no reading. The script's reads go outside the
runner, three image pulls from ghcr.io and the Ubuntu and Debian archives that apt reads, whose
speed no run here sets, and the slowest script step above took 2.75 times the fastest (55 s
against 20 s). Twice the slowest job, the margin `.github/ci-notes/dispatch-unit-repeat.md` takes,
would be 4 minutes, and a day on which a pull or an archive is slow could then end on the budget
rather than on a verdict. Ten minutes still ends a hung run 350 minutes before GitHub's default of
360.

Measure again when the script gains a container or a read of another archive, or when a run of
the workflow comes near the budget.
