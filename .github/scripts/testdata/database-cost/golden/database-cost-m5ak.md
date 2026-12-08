## Suites over 8 minutes and each cost on them

A suite is a ci.yaml job; its work path is its longest chain of job times through needs:, with changes left out, each job's time its work, from its first step's start to its last step's end, the slower of its runs in this attempt and in the second attempt where one is given. A suite over 480 s is over the bar, and so is each of its jobs whose own chain is.

Each job over the bar that holds database work is one of two kinds. Database work decides it when its time less its whole database wall share, carried costs included, is at most 480 s: its other costs are taken largest first while the time that decides (its time, or its after time at the last kept cut), less the wall share that open pull requests carry and the costs taken since, passes 480 s. Otherwise other work holds it over the bar: each other cost whose wall share is at least its line, the larger of 15 s and the difference between its two runs, is taken, and each smaller one is below its run-to-run spread. A carried cost (a disposition that starts with `carried`) and the tests' subject (one that starts with `what the test checks`) are passed over on both kinds.

A cost is a package's clones, templates, seeds, migrations, scratch Dispatch boots or drops in a job, in one part: `template`, on a template database that no storetest.OpenFrom callback prepares (Open's template and the filled templates cloned from it); `corpus template`, on a template database such a callback prepares; and `test database`, on any other. Each part has its own wall share and disposition.

### Suites

| suite | work path s | jobs over the bar | over the bar |
| --- | --- | --- | --- |
| ci-ok | 947.00 | ci-ok (947 s) | yes |
| lint | 942.00 | lint (942 s) | yes |
| envoy-go-race | 908.00 | envoy-go-race (leg 5) (570 s), envoy-go-race (leg 4) (588 s), envoy-go-race (leg 6) (908 s) | yes |
| envoy-go-race-api | 898.00 | envoy-go-race-api (leg 3) (672 s), envoy-go-race-api (leg 2) (898 s), envoy-go-race-api (leg 1) (542 s) | yes |
| daemon-go | 787.00 | daemon-go (leg 2) (546 s), daemon-go-race (leg 3) (787 s), daemon-go (leg 3) (563 s), daemon-go-race (leg 1) (655 s), daemon-go-race (leg 2) (637 s) | yes |
| pi-legion | 704.00 | pi-legion (704 s) | yes |
| envoy-go | 703.00 | envoy-go (race-impossible) (491 s), envoy-go (alone) (610 s), envoy-go (leg 3) (703 s) | yes |
| envoy-go-race-docs | 646.00 | envoy-go-race-docs (leg 1) (534 s), envoy-go-race-docs (leg 2) (646 s), envoy-go-race-docs (leg 3) (482 s) | yes |
| dispatch-memory | 624.00 | dispatch-memory (624 s) | yes |
| envoy-go-build | 594.00 | envoy-go-build (594 s) | yes |
| dispatch-two-builds | 533.00 | dispatch-two-builds (533 s) | yes |
| envoy-go-claim-model | 432.00 |  | no |
| dispatch-browser-pr | 406.00 |  | no |
| docs | 393.00 |  | no |
| claude-envoy | 385.00 |  | no |
| text-checks | 373.00 |  | no |
| worker-image | 345.00 |  | no |
| envoy-session-stall | 334.00 |  | no |
| dispatch-multiprocess | 298.00 |  | no |
| step-models-chain | 281.00 |  | no |
| listener-server-change | 231.00 |  | no |
| envoy-infra-build | 192.00 |  | no |
| typecheck | 187.00 |  | no |
| broker-multiprocess | 179.00 |  | no |
| plugin-pack | 176.00 |  | no |
| private-names-port | 114.00 |  | no |
| ci-filters | 85.00 |  | no |
| tooling-checks | 73.00 |  | no |
| pi-shared | 53.00 |  | no |
| pi-legion-build | 37.00 |  | no |
| conflicts-script | 23.00 |  | no |
| priority-conflicts | 6.00 |  | no |
| pr-title | 5.00 |  | no |
| changelog-fragments | 4.00 |  | no |

### Jobs over the bar

| job | this run s | second run s | time s | database wall share s | without database work s | kind | line s |
| --- | --- | --- | --- | --- | --- | --- | --- |
| envoy-go-race / envoy-go-race (leg 5) | 570.00 | 410.00 | 570.00 | not read: its database costs are not read | not read: its database costs are not read | not read: its database costs are not read |  |
| envoy-go-race / envoy-go-race (leg 4) | 588.00 | 548.00 | 588.00 | 50.79 | 537.21 | other work holds | 40.00 |
| envoy-go-race / envoy-go-race (leg 6) | 908.00 | 689.00 | 908.00 | not read: its database costs are not read | not read: its database costs are not read | not read: its database costs are not read |  |
| envoy-go-race-api / envoy-go-race-api (leg 3) | 672.00 | 517.00 | 672.00 | 183.95 | 488.05 | other work holds | 155.00 |
| envoy-go-race-api / envoy-go-race-api (leg 2) | 831.00 | 898.00 | 898.00 | 216.11 | 681.89 | other work holds | 67.00 |
| envoy-go-race-api / envoy-go-race-api (leg 1) | 542.00 | 536.00 | 542.00 | 208.27 | 333.73 | database work decides |  |
| daemon-go / daemon-go (leg 2) | 518.00 | 546.00 | 546.00 | not read: its database costs are not read | not read: its database costs are not read | not read: its database costs are not read |  |
| daemon-go / daemon-go-race (leg 3) | 767.00 | 787.00 | 787.00 | 44.53 | 742.47 | other work holds | 20.00 |
| daemon-go / daemon-go (leg 3) | 563.00 | 523.00 | 563.00 | 379.94 | 183.06 | database work decides |  |
| daemon-go / daemon-go-race (leg 1) | 655.00 | 543.00 | 655.00 | 39.59 | 615.41 | other work holds | 112.00 |
| daemon-go / daemon-go-race (leg 2) | 637.00 | 609.00 | 637.00 | 29.75 | 607.25 | other work holds | 28.00 |
| pi-legion / pi-legion | 704.00 | 621.00 | 704.00 | 12.02 | 691.98 | other work holds | 83.00 |
| envoy-go / envoy-go (race-impossible) | 487.00 | 491.00 | 491.00 | 190.78 | 300.22 | database work decides |  |
| envoy-go / envoy-go (alone) | 610.00 | 599.00 | 610.00 | 132.88 | 477.12 | database work decides |  |
| envoy-go / envoy-go (leg 3) | 698.00 | 703.00 | 703.00 | 148.43 | 554.57 | other work holds | 15.00 |
| envoy-go-race-docs / envoy-go-race-docs (leg 1) | 534.00 | 516.00 | 534.00 | 58.03 | 475.97 | database work decides |  |
| envoy-go-race-docs / envoy-go-race-docs (leg 2) | 498.00 | 646.00 | 646.00 | 37.56 | 608.44 | other work holds | 148.00 |
| envoy-go-race-docs / envoy-go-race-docs (leg 3) | 482.00 | 462.00 | 482.00 | 28.14 | 453.86 | database work decides |  |
| dispatch-memory / dispatch-memory | 613.00 | 624.00 | 624.00 | 5.26 | 618.74 | other work holds | 15.00 |
| dispatch-two-builds / dispatch-two-builds | 532.00 | 533.00 | 533.00 | 17.61 | 515.39 | other work holds | 15.00 |

### Database costs on envoy-go-race / envoy-go-race (leg 5)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| not read: the run holds no go test events of this job |  |  |  |  | not read | TBD |

envoy-go-race / envoy-go-race (leg 5): its runs took 570.00 s here and 410.00 s in the second attempt, so its time is 570.00 s; its database costs are not read, so its kind and what remains are not known.

### Database costs on envoy-go-race / envoy-go-race (leg 4)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/delivery | migrations | template | 19.28 | 19.28 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/delivery | seeds | test database | 13.67 | 13.67 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/delivery | clones | test database | 36.26 | 11.23 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/store/storetest | clones | test database | 4.89 | 4.79 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/cipher/natscallout | migrations | template | 0.68 | 0.68 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/store/storetest | seeds | template | 0.45 | 0.45 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/store/storetest | templates | template | 0.42 | 0.42 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/cipher/natscallout | clones | test database | 0.13 | 0.07 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/store/storetest | templates | corpus template | 0.07 | 0.07 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/delivery | templates | template | 0.06 | 0.06 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/cipher/natscallout | drops | test database | 0.05 | 0.03 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/cipher/natscallout | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 40.00 s) | TBD |
| packages/envoy/internal/dispatch/delivery | migrations | test database | 0.01 | 0.01 | below the job's run-to-run spread (line 40.00 s) | TBD |

envoy-go-race / envoy-go-race (leg 4): other work holds it over the bar: its runs took 588.00 s here and 548.00 s in the second attempt, so its time is 588.00 s; without all 50.79 s of its database wall share it would still take 537.21 s, over 480 s. Its line is 40.00 s, the larger of 15 s and the 40.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 588.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 50.79 s below its line and 537.21 s not database work.

### Database costs on envoy-go-race / envoy-go-race (leg 6)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| not read: the run holds no go test events of this job |  |  |  |  | not read | TBD |

envoy-go-race / envoy-go-race (leg 6): its runs took 908.00 s here and 689.00 s in the second attempt, so its time is 908.00 s; its database costs are not read, so its kind and what remains are not known.

The table "Tests on envoy-go-race whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

### Database costs on envoy-go-race-api / envoy-go-race-api (leg 3)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/api | templates | corpus template | 116.25 | 116.25 | below the job's run-to-run spread (line 155.00 s) | TBD |
| packages/envoy/internal/dispatch/api | clones | test database | 179.43 | 27.33 | below the job's run-to-run spread (line 155.00 s) | TBD |
| packages/envoy/internal/dispatch/api | migrations | template | 19.63 | 19.63 | below the job's run-to-run spread (line 155.00 s) | TBD |
| packages/envoy/internal/dispatch/api | migrations | corpus template | 14.97 | 14.97 | below the job's run-to-run spread (line 155.00 s) | TBD |
| packages/envoy/internal/dispatch/api | seeds | test database | 37.68 | 5.58 | below the job's run-to-run spread (line 155.00 s) | TBD |
| packages/envoy/internal/dispatch/api | templates | template | 0.13 | 0.13 | below the job's run-to-run spread (line 155.00 s) | TBD |
| packages/envoy/internal/dispatch/api | drops | test database | 0.40 | 0.06 | below the job's run-to-run spread (line 155.00 s) | TBD |

envoy-go-race-api / envoy-go-race-api (leg 3): other work holds it over the bar: its runs took 672.00 s here and 517.00 s in the second attempt, so its time is 672.00 s; without all 183.95 s of its database wall share it would still take 488.05 s, over 480 s. Its line is 155.00 s, the larger of 15 s and the 155.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 672.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 183.95 s below its line and 488.05 s not database work.

### Database costs on envoy-go-race-api / envoy-go-race-api (leg 2)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/api | templates | corpus template | 128.37 | 128.37 | take | TBD |
| packages/envoy/internal/dispatch/api | clones | test database | 226.56 | 34.28 | below the job's run-to-run spread (line 67.00 s) | TBD |
| packages/envoy/internal/dispatch/api | migrations | template | 19.64 | 19.64 | below the job's run-to-run spread (line 67.00 s) | TBD |
| packages/envoy/internal/dispatch/api | migrations | corpus template | 17.85 | 17.85 | below the job's run-to-run spread (line 67.00 s) | TBD |
| packages/envoy/internal/dispatch/api | seeds | template | 14.42 | 14.42 | below the job's run-to-run spread (line 67.00 s) | TBD |
| packages/envoy/internal/dispatch/api | seeds | test database | 3.15 | 0.73 | below the job's run-to-run spread (line 67.00 s) | TBD |
| packages/envoy/internal/dispatch/api | migrations | test database | 3.94 | 0.56 | below the job's run-to-run spread (line 67.00 s) | TBD |
| packages/envoy/internal/dispatch/api | templates | template | 0.22 | 0.22 | below the job's run-to-run spread (line 67.00 s) | TBD |
| packages/envoy/internal/dispatch/api | drops | test database | 0.30 | 0.04 | below the job's run-to-run spread (line 67.00 s) | TBD |

envoy-go-race-api / envoy-go-race-api (leg 2): other work holds it over the bar: its runs took 831.00 s here and 898.00 s in the second attempt, so its time is 898.00 s; without all 216.11 s of its database wall share it would still take 681.89 s, over 480 s. Its line is 67.00 s, the larger of 15 s and the 67.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 769.63 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 87.74 s below its line and 681.89 s not database work.

### Database costs on envoy-go-race-api / envoy-go-race-api (leg 1)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/api | templates | corpus template | 134.45 | 134.45 | take | TBD |
| packages/envoy/internal/dispatch/api | clones | test database | 187.84 | 25.79 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | migrations | template | 19.79 | 19.79 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | seeds | template | 14.87 | 14.87 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | migrations | corpus template | 11.69 | 11.69 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | seeds | test database | 8.68 | 1.39 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | templates | template | 0.24 | 0.24 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | drops | test database | 0.32 | 0.04 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | migrations | test database | 0.10 | 0.01 | no cost needed | TBD |

envoy-go-race-api / envoy-go-race-api (leg 1): the time that decides is the slower of its chains in the two runs, 542.00 s. It passes 480 s, so the next cost to take is packages/envoy/internal/dispatch/api templates (corpus template) (134.45 s of wall). Taking each cost marked take brings it to 407.55 s. Database work decides it: its runs took 542.00 s here and 536.00 s in the second attempt, so its time is 542.00 s; without all 208.27 s of its database wall share it would take 333.73 s, at most 480 s.

The table "Tests on envoy-go-race-api whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

### Database costs on daemon-go / daemon-go (leg 2)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| not read: the run holds no go test events of this job |  |  |  |  | not read | TBD |

daemon-go / daemon-go (leg 2): its runs took 518.00 s here and 546.00 s in the second attempt, so its time is 546.00 s; its database costs are not read, so its kind and what remains are not known.

### Database costs on daemon-go / daemon-go-race (leg 3)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/daemon/internal/daemon | clones | test database | 75.63 | 21.35 | take | TBD |
| packages/daemon/internal/daemon | migrations | test database | 22.26 | 13.68 | below the job's run-to-run spread (line 20.00 s) | TBD |
| packages/daemon/internal/daemon | seeds | test database | 5.96 | 5.46 | below the job's run-to-run spread (line 20.00 s) | TBD |
| packages/daemon/internal/daemon | migrations | template | 2.08 | 2.08 | below the job's run-to-run spread (line 20.00 s) | TBD |
| packages/daemon/internal/daemon | drops | test database | 4.08 | 1.82 | below the job's run-to-run spread (line 20.00 s) | TBD |
| packages/daemon/internal/daemon | templates | template | 0.09 | 0.09 | below the job's run-to-run spread (line 20.00 s) | TBD |
| packages/daemon/internal/daemon | drops | template | 0.05 | 0.05 | below the job's run-to-run spread (line 20.00 s) | TBD |

daemon-go / daemon-go-race (leg 3): other work holds it over the bar: its runs took 767.00 s here and 787.00 s in the second attempt, so its time is 787.00 s; without all 44.53 s of its database wall share it would still take 742.47 s, over 480 s. Its line is 20.00 s, the larger of 15 s and the 20.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 765.65 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 23.18 s below its line and 742.47 s not database work.

### Database costs on daemon-go / daemon-go (leg 3)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/daemon/internal/admit | clones | test database | 130.91 | 130.88 | carried part | carried by #7111 (ACME-7856) |
| packages/daemon/internal/workflow | clones | test database | 370.54 | 107.10 | no cost needed | TBD |
| packages/daemon/internal/api | clones | test database | 100.05 | 100.05 | no cost needed | TBD |
| packages/daemon/internal/runtime/sandbox | migrations | template | 24.10 | 24.10 | no cost needed | TBD |
| packages/daemon/internal/api | migrations | template | 4.55 | 4.55 | no cost needed | TBD |
| packages/daemon/internal/workflow | migrations | template | 3.78 | 3.78 | no cost needed | TBD |
| packages/daemon/internal/admit | migrations | template | 3.67 | 3.67 | carried part | carried by #7111 (ACME-7856) |
| packages/daemon/internal/admit | seeds | test database | 1.73 | 1.73 | carried part | carried by #7111 (ACME-7856) |
| packages/daemon/internal/supervise | migrations | template | 1.44 | 1.44 | no cost needed | TBD |
| packages/daemon/internal/workflow | seeds | test database | 1.98 | 0.57 | no cost needed | TBD |
| packages/daemon/internal/admit | migrations | test database | 0.55 | 0.55 | carried part | carried by #7111 (ACME-7856) |
| packages/daemon/internal/workflow | migrations | test database | 1.49 | 0.43 | no cost needed | TBD |
| packages/daemon/internal/admit | templates | template | 0.15 | 0.15 | carried part | carried by #7111 (ACME-7856) |
| packages/daemon/internal/runtime/sandbox | clones | test database | 0.95 | 0.13 | no cost needed | TBD |
| packages/daemon/internal/runtime/sandbox | drops | template | 0.13 | 0.13 | no cost needed | TBD |
| packages/daemon/internal/runtime/sandbox | templates | template | 0.12 | 0.12 | no cost needed | TBD |
| packages/daemon/internal/api | templates | template | 0.11 | 0.11 | no cost needed | TBD |
| packages/daemon/internal/api | drops | template | 0.09 | 0.09 | no cost needed | TBD |
| packages/daemon/internal/admit | drops | template | 0.08 | 0.08 | carried part | carried by #7111 (ACME-7856) |
| packages/daemon/internal/workflow | drops | template | 0.08 | 0.08 | no cost needed | TBD |
| packages/daemon/internal/supervise | templates | template | 0.05 | 0.05 | no cost needed | TBD |
| packages/daemon/internal/workflow | drops | test database | 0.15 | 0.04 | no cost needed | TBD |
| packages/daemon/internal/supervise | clones | test database | 0.04 | 0.04 | no cost needed | TBD |
| packages/daemon/internal/workflow | templates | template | 0.04 | 0.04 | no cost needed | TBD |
| packages/daemon/internal/supervise | drops | template | 0.03 | 0.03 | no cost needed | TBD |

daemon-go / daemon-go (leg 3): the time that decides is the slower of its chains in the two runs, 563.00 s; less the 137.06 s of wall share that open pull requests carry, 425.94 s. It is within 480 s: no cost is needed. Database work decides it: its runs took 563.00 s here and 523.00 s in the second attempt, so its time is 563.00 s; without all 379.94 s of its database wall share it would take 183.06 s, at most 480 s. With each cost it takes taken it would still take 563.00 s, over 480 s: 137.06 s carried, 0.00 s the tests' subject, 242.88 s it need not take and 183.06 s not database work.

### Database costs on daemon-go / daemon-go-race (leg 1)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/daemon/internal/daemon | clones | test database | 73.32 | 23.36 | below the job's run-to-run spread (line 112.00 s) | TBD |
| packages/daemon/internal/daemon | migrations | test database | 15.37 | 7.39 | below the job's run-to-run spread (line 112.00 s) | TBD |
| packages/daemon/internal/daemon | seeds | test database | 15.77 | 5.12 | below the job's run-to-run spread (line 112.00 s) | TBD |
| packages/daemon/internal/daemon | migrations | template | 2.29 | 2.29 | below the job's run-to-run spread (line 112.00 s) | TBD |
| packages/daemon/internal/daemon | drops | test database | 3.09 | 1.30 | below the job's run-to-run spread (line 112.00 s) | TBD |
| packages/daemon/internal/daemon | templates | template | 0.09 | 0.09 | below the job's run-to-run spread (line 112.00 s) | TBD |
| packages/daemon/internal/daemon | drops | template | 0.04 | 0.04 | below the job's run-to-run spread (line 112.00 s) | TBD |

daemon-go / daemon-go-race (leg 1): other work holds it over the bar: its runs took 655.00 s here and 543.00 s in the second attempt, so its time is 655.00 s; without all 39.59 s of its database wall share it would still take 615.41 s, over 480 s. Its line is 112.00 s, the larger of 15 s and the 112.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 655.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 39.59 s below its line and 615.41 s not database work.

### Database costs on daemon-go / daemon-go-race (leg 2)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/daemon/internal/daemon | clones | test database | 57.15 | 14.93 | below the job's run-to-run spread (line 28.00 s) | TBD |
| packages/daemon/internal/daemon | seeds | test database | 33.76 | 8.67 | below the job's run-to-run spread (line 28.00 s) | TBD |
| packages/daemon/internal/daemon | migrations | test database | 12.12 | 3.76 | below the job's run-to-run spread (line 28.00 s) | TBD |
| packages/daemon/internal/daemon | drops | test database | 4.34 | 1.29 | below the job's run-to-run spread (line 28.00 s) | TBD |
| packages/daemon/internal/daemon | migrations | template | 0.99 | 0.99 | below the job's run-to-run spread (line 28.00 s) | TBD |
| packages/daemon/internal/daemon | drops | template | 0.07 | 0.07 | below the job's run-to-run spread (line 28.00 s) | TBD |
| packages/daemon/internal/daemon | templates | template | 0.04 | 0.04 | below the job's run-to-run spread (line 28.00 s) | TBD |

daemon-go / daemon-go-race (leg 2): other work holds it over the bar: its runs took 637.00 s here and 609.00 s in the second attempt, so its time is 637.00 s; without all 29.75 s of its database wall share it would still take 607.25 s, over 480 s. Its line is 28.00 s, the larger of 15 s and the 28.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 637.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 29.75 s below its line and 607.25 s not database work.

The table "Tests on daemon-go whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

### Database costs on pi-legion / pi-legion

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/daemon/internal/workflow | migrations | template | 6.65 | 6.65 | below the job's run-to-run spread (line 83.00 s) | TBD |
| packages/daemon/internal/api | migrations | template | 4.02 | 4.02 | below the job's run-to-run spread (line 83.00 s) | TBD |
| packages/daemon/internal/workflow | clones | test database | 0.63 | 0.63 | below the job's run-to-run spread (line 83.00 s) | TBD |
| packages/daemon/internal/workflow | templates | template | 0.25 | 0.25 | below the job's run-to-run spread (line 83.00 s) | TBD |
| packages/daemon/internal/api | clones | test database | 0.24 | 0.24 | below the job's run-to-run spread (line 83.00 s) | TBD |
| packages/daemon/internal/api | templates | template | 0.11 | 0.11 | below the job's run-to-run spread (line 83.00 s) | TBD |
| packages/daemon/internal/workflow | drops | template | 0.08 | 0.08 | below the job's run-to-run spread (line 83.00 s) | TBD |
| packages/daemon/internal/api | drops | template | 0.04 | 0.04 | below the job's run-to-run spread (line 83.00 s) | TBD |

pi-legion / pi-legion: other work holds it over the bar: its runs took 704.00 s here and 621.00 s in the second attempt, so its time is 704.00 s; without all 12.02 s of its database wall share it would still take 691.98 s, over 480 s. Its line is 83.00 s, the larger of 15 s and the 83.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 704.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 12.02 s below its line and 691.98 s not database work.

The table "Tests on pi-legion whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

### Database costs on envoy-go / envoy-go (race-impossible)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/api | seeds | corpus template | 122.01 | 122.01 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | clones | test database | 22.88 | 22.86 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | migrations | template | 12.85 | 12.85 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/api | templates | corpus template | 11.44 | 11.44 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | seeds | test database | 6.11 | 6.11 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | migrations | corpus template | 5.27 | 5.27 | no cost needed | TBD |
| packages/envoy/internal/dispatch/docs | migrations | template | 5.21 | 5.21 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/api | migrations | test database | 4.09 | 4.09 | no cost needed | TBD |
| packages/envoy/internal/dispatch/docs | clones | test database | 0.69 | 0.64 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | templates | template | 0.23 | 0.23 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/docs | templates | template | 0.07 | 0.07 | carried part | carried by #6073 (ACME-6363) |

envoy-go / envoy-go (race-impossible): the time that decides is the slower of its chains in the two runs, 491.00 s; less the 18.36 s of wall share that open pull requests carry, 472.64 s. It is within 480 s: no cost is needed. Database work decides it: its runs took 487.00 s here and 491.00 s in the second attempt, so its time is 491.00 s; without all 190.78 s of its database wall share it would take 300.22 s, at most 480 s. With each cost it takes taken it would still take 491.00 s, over 480 s: 18.36 s carried, 0.00 s the tests' subject, 172.42 s it need not take and 300.22 s not database work.

### Database costs on envoy-go / envoy-go (alone)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/api | templates | corpus template | 65.01 | 65.01 | take | TBD |
| packages/envoy/internal/dispatch/docs | migrations | template | 5.77 | 5.77 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/api | migrations | template | 5.62 | 5.62 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/delivery | migrations | template | 5.61 | 5.61 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/embedqueue | migrations | template | 5.58 | 5.58 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/outbox | migrations | template | 5.56 | 5.56 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/textversions | migrations | template | 5.55 | 5.55 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/architecture | migrations | template | 5.51 | 5.51 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/duty | migrations | template | 5.48 | 5.48 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/cmd/dispatch | migrations | template | 5.45 | 5.45 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/pglisten | migrations | template | 5.33 | 5.33 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/api | seeds | template | 3.48 | 3.48 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/api | clones | test database | 2.28 | 2.28 | take | TBD |
| packages/envoy/internal/dispatch/api | migrations | corpus template | 1.80 | 1.80 | take | TBD |
| packages/envoy/internal/dispatch/docs | seeds | template | 1.50 | 1.50 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/docs | clones | test database | 0.84 | 0.84 | no cost needed | TBD |
| packages/envoy/internal/dispatch/outbox | clones | test database | 0.46 | 0.46 | no cost needed | TBD |
| packages/envoy/cmd/dispatch | clones | test database | 0.40 | 0.40 | no cost needed | TBD |
| packages/envoy/cmd/cipher | migrations | template | 0.27 | 0.27 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/embedqueue | clones | test database | 0.21 | 0.21 | no cost needed | TBD |
| packages/envoy/internal/dispatch/api | templates | template | 0.19 | 0.19 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/textversions | templates | template | 0.13 | 0.13 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/store/storetest | clones | test database | 0.11 | 0.11 | no cost needed | TBD |
| packages/envoy/internal/dispatch/textversions | clones | test database | 0.09 | 0.09 | no cost needed | TBD |
| packages/envoy/internal/dispatch/architecture | clones | test database | 0.08 | 0.08 | no cost needed | TBD |
| packages/envoy/internal/dispatch/delivery | clones | test database | 0.08 | 0.08 | no cost needed | TBD |
| packages/envoy/internal/dispatch/docs | templates | template | 0.08 | 0.08 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/duty | clones | test database | 0.08 | 0.08 | no cost needed | TBD |
| packages/envoy/internal/pglisten | clones | test database | 0.04 | 0.04 | no cost needed | TBD |
| packages/envoy/cmd/dispatch | templates | template | 0.03 | 0.03 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/architecture | templates | template | 0.03 | 0.03 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/delivery | templates | template | 0.03 | 0.03 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/duty | templates | template | 0.03 | 0.03 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/embedqueue | templates | template | 0.03 | 0.03 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/outbox | templates | template | 0.03 | 0.03 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/internal/dispatch/textversions | seeds | test database | 0.03 | 0.03 | no cost needed | TBD |
| packages/envoy/internal/pglisten | templates | template | 0.03 | 0.03 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/cmd/cipher | clones | test database | 0.02 | 0.02 | no cost needed | TBD |
| packages/envoy/cmd/cipher | templates | template | 0.02 | 0.02 | carried part | carried by #6073 (ACME-6363) |
| packages/envoy/cmd/cipher | drops | test database | 0.01 | 0.01 | no cost needed | TBD |

envoy-go / envoy-go (alone): the time that decides is the slower of its chains in the two runs, 610.00 s; less the 61.34 s of wall share that open pull requests carry, 548.66 s. It passes 480 s, so the next cost to take is packages/envoy/internal/dispatch/api templates (corpus template) (65.01 s of wall). Taking each cost marked take brings it to 479.57 s. Database work decides it: its runs took 610.00 s here and 599.00 s in the second attempt, so its time is 610.00 s; without all 132.88 s of its database wall share it would take 477.12 s, at most 480 s. With each cost it takes taken it would still take 540.91 s, over 480 s: 61.34 s carried, 0.00 s the tests' subject, 2.45 s it need not take and 477.12 s not database work.

### Database costs on envoy-go / envoy-go (leg 3)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/githubapp/ratelimit | migrations | template | 8.47 | 8.47 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/prioritystore | migrations | template | 8.20 | 8.20 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | migrations | template | 6.97 | 6.97 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion | migrations | template | 6.48 | 6.48 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/metrics | migrations | template | 6.47 | 6.47 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch-seed | migrations | template | 6.18 | 6.18 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/duty | migrations | template | 6.10 | 6.10 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion | clones | test database | 5.08 | 5.08 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/dashboard | migrations | template | 5.00 | 5.00 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/startup | migrations | template | 4.70 | 4.70 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/githubapp | migrations | template | 4.69 | 4.69 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | clones | test database | 9.42 | 4.51 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/architecture | migrations | template | 4.00 | 4.00 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/deliveryaudit | migrations | template | 3.98 | 3.98 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legionfacts/independent | migrations | template | 3.96 | 3.96 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/evals/independent | migrations | template | 3.94 | 3.94 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/pmdoc/schemanodes | migrations | template | 3.92 | 3.92 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/legiontest | migrations | template | 3.80 | 3.80 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/specresults | migrations | template | 3.76 | 3.76 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/asks | migrations | template | 3.66 | 3.66 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/texttrees | migrations | template | 3.66 | 3.66 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/cmd/seed-issue-shape | migrations | template | 3.65 | 3.65 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/processes | migrations | template | 3.65 | 3.65 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/sessionanswers | migrations | template | 3.52 | 3.52 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/access | migrations | template | 3.34 | 3.34 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/events | migrations | template | 3.34 | 3.34 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/workflowstore | migrations | template | 3.28 | 3.28 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | templates | corpus template | 2.28 | 2.28 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/sessionanswers | seeds | template | 1.65 | 1.65 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/workflowstore | clones | test database | 1.57 | 1.57 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | migrations | corpus template | 1.51 | 1.51 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/access | clones | test database | 1.44 | 1.44 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/architecture | clones | test database | 4.47 | 1.20 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/processes | clones | test database | 1.42 | 1.15 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch-seed | clones | test database | 2.83 | 1.01 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/duty | clones | test database | 3.84 | 1.00 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/dashboard | clones | test database | 0.95 | 0.95 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/githubapp | clones | test database | 0.74 | 0.74 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/metrics | clones | test database | 0.69 | 0.69 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/events | clones | test database | 1.62 | 0.58 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/metrics | seeds | test database | 0.51 | 0.51 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | seeds | test database | 2.00 | 0.38 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/legiontest | seeds | test database | 0.34 | 0.34 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/texttrees | clones | test database | 0.27 | 0.27 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/prioritystore | clones | test database | 0.25 | 0.25 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | migrations | test database | 1.26 | 0.24 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legionfacts/independent | seeds | test database | 0.22 | 0.22 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/githubapp/ratelimit | clones | test database | 0.21 | 0.21 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/deliveryaudit | clones | test database | 0.19 | 0.19 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legionfacts/independent | clones | test database | 0.18 | 0.18 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/legiontest | clones | test database | 0.16 | 0.16 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/startup | clones | test database | 0.42 | 0.14 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/sessionanswers | clones | test database | 0.32 | 0.13 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/asks | clones | test database | 0.10 | 0.10 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/pmdoc/schemanodes | clones | test database | 0.10 | 0.10 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/specresults | clones | test database | 0.18 | 0.06 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/sessionanswers | templates | template | 0.06 | 0.06 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/prioritystore | templates | template | 0.05 | 0.05 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | templates | template | 0.04 | 0.04 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/dashboard | templates | template | 0.04 | 0.04 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/duty | templates | template | 0.04 | 0.04 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/evals/independent | templates | template | 0.04 | 0.04 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion | templates | template | 0.04 | 0.04 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/processes | templates | template | 0.04 | 0.04 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch-seed | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/architecture | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/cmd/seed-issue-shape | clones | test database | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/deliveryaudit | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/events | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/githubapp | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/githubapp/ratelimit | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/legiontest | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legion/metrics | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/legionfacts/independent | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/pmdoc/schemanodes | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/specresults | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/startup | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/texttrees | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/workflowstore | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/access | templates | template | 0.02 | 0.02 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/asks | templates | template | 0.02 | 0.02 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/cmd/seed-issue-shape | templates | template | 0.02 | 0.02 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch-seed | migrations | test database | 0.02 | 0.01 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/evals/independent | clones | test database | 0.26 | 0.00 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/internal/dispatch/evals/independent | seeds | test database | 0.14 | 0.00 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch-seed | seeds | test database | 0.01 | 0.00 | below the job's run-to-run spread (line 15.00 s) | TBD |

envoy-go / envoy-go (leg 3): other work holds it over the bar: its runs took 698.00 s here and 703.00 s in the second attempt, so its time is 703.00 s; without all 148.43 s of its database wall share it would still take 554.57 s, over 480 s. Its line is 15.00 s, the larger of 15 s and the 5.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 703.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 148.43 s below its line and 554.57 s not database work.

The table "Tests on envoy-go whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

### Database costs on envoy-go-race-docs / envoy-go-race-docs (leg 1)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/docs | migrations | template | 45.03 | 45.03 | take | TBD |
| packages/envoy/internal/dispatch/docs | clones | test database | 39.08 | 12.87 | take | TBD |
| packages/envoy/internal/dispatch/docs | templates | template | 0.13 | 0.13 | no cost needed | TBD |

envoy-go-race-docs / envoy-go-race-docs (leg 1): the time that decides is the slower of its chains in the two runs, 534.00 s. It passes 480 s, so the next cost to take is packages/envoy/internal/dispatch/docs migrations (template) (45.03 s of wall). Taking each cost marked take brings it to 476.10 s. Database work decides it: its runs took 534.00 s here and 516.00 s in the second attempt, so its time is 534.00 s; without all 58.03 s of its database wall share it would take 475.97 s, at most 480 s.

### Database costs on envoy-go-race-docs / envoy-go-race-docs (leg 2)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/docs | migrations | template | 27.67 | 27.67 | below the job's run-to-run spread (line 148.00 s) | TBD |
| packages/envoy/internal/dispatch/docs | clones | test database | 31.21 | 9.82 | below the job's run-to-run spread (line 148.00 s) | TBD |
| packages/envoy/internal/dispatch/docs | templates | template | 0.07 | 0.07 | below the job's run-to-run spread (line 148.00 s) | TBD |

envoy-go-race-docs / envoy-go-race-docs (leg 2): other work holds it over the bar: its runs took 498.00 s here and 646.00 s in the second attempt, so its time is 646.00 s; without all 37.56 s of its database wall share it would still take 608.44 s, over 480 s. Its line is 148.00 s, the larger of 15 s and the 148.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 646.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 37.56 s below its line and 608.44 s not database work.

### Database costs on envoy-go-race-docs / envoy-go-race-docs (leg 3)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/docs | migrations | template | 18.04 | 18.04 | take | TBD |
| packages/envoy/internal/dispatch/docs | clones | test database | 34.43 | 10.05 | no cost needed | TBD |
| packages/envoy/internal/dispatch/docs | templates | template | 0.05 | 0.05 | no cost needed | TBD |

envoy-go-race-docs / envoy-go-race-docs (leg 3): the time that decides is the slower of its chains in the two runs, 482.00 s. It passes 480 s, so the next cost to take is packages/envoy/internal/dispatch/docs migrations (template) (18.04 s of wall). Taking each cost marked take brings it to 463.96 s. Database work decides it: its runs took 482.00 s here and 462.00 s in the second attempt, so its time is 482.00 s; without all 28.14 s of its database wall share it would take 453.86 s, at most 480 s.

The table "Tests on envoy-go-race-docs whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

### Database costs on dispatch-memory / dispatch-memory

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/cmd/dispatch | migrations | template | 3.96 | 3.96 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | clones | test database | 3.30 | 1.27 | below the job's run-to-run spread (line 15.00 s) | TBD |
| packages/envoy/cmd/dispatch | templates | template | 0.03 | 0.03 | below the job's run-to-run spread (line 15.00 s) | TBD |

dispatch-memory / dispatch-memory: other work holds it over the bar: its runs took 613.00 s here and 624.00 s in the second attempt, so its time is 624.00 s; without all 5.26 s of its database wall share it would still take 618.74 s, over 480 s. Its line is 15.00 s, the larger of 15 s and the 11.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 624.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 5.26 s below its line and 618.74 s not database work.

The table "Tests on dispatch-memory whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

### Database costs on dispatch-two-builds / dispatch-two-builds

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/cmd/dispatch | templates | corpus template | 16.02 | 16.02 | take | TBD |
| packages/envoy/cmd/dispatch | clones | test database | 1.59 | 1.59 | below the job's run-to-run spread (line 15.00 s) | TBD |

dispatch-two-builds / dispatch-two-builds: other work holds it over the bar: its runs took 532.00 s here and 533.00 s in the second attempt, so its time is 533.00 s; without all 17.61 s of its database wall share it would still take 515.39 s, over 480 s. Its line is 15.00 s, the larger of 15 s and the 1.00 s between its two runs: each cost whose wall share is at least its line is taken, and each smaller one is below its run-to-run spread. With each cost it takes taken it would still take 516.98 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 1.59 s below its line and 515.39 s not database work.

The table "Tests on dispatch-two-builds whose spans explain less than half their elapsed" is in `m5ak-detail.txt`, beside this document.

