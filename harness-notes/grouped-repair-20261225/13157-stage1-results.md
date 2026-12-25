# #13157 stage-one results at unchanged d15801bf

Parent inspected the tracked test diff and the four corrupted-main controls, then ran `run-pi-red.sh` once under `/legion/scratch/tmp/infra9352.build.lock` in `wfix13157/packages/pi-envoy`.
Full stdout+stderr captured by the tool is preserved in `13157-red-complete.log`; `13157-red.log` contains stdout only because Bun writes its test report to stderr. The latter is not the result record.

- Focused production-extension selection: 7 pass, 9 fail, 95 filtered, 16 selected cases, 7.02 s in the pod. Failures are two unknown-second-return recovery variants, current replay removal after already-subscribe, forgotten-agent subscribed case, omitted-topic unsubscribe after silent move, both cancelled pending-role variants, and both silent-move role-opening operations. Paired controls passed.
- Role-only ownership selection: 2 pass, 1 fail, 24 filtered, 3 selected cases, 193 ms in the pod. Own-topic/new-follow close incorrectly returns the owned topic; both controls passed.
- Comparator controls: 1 pass, 4 fail, 113 filtered, 5 selected cases, 1.479 s in the pod. Each control reached its intended final difference assertion; setup assertions passed. The preserved row48 goal control passed.

No production/comparator implementation changed during this run. Frozen comparator SHA-256 is `fbc7b41cb9cf8d61425120a2df7899cb65b04b35633c24da5a4ca4b8ddd2a3f9`; frozen main snapshots and the stage-one test hashes are in `13157-stage1.md`.
This is red evidence, not a repaired-head pass. Parent authorized stage two through `agent://Joint13157` after reading the results. The worker runs no checks; parent will serialize them after its implementation report.
