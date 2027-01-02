# Review tools of INFRA-9913 (scratch, never merged)

- `stress/`: 250 random cases per round of kept role messages through a silence of the hub. `run-base.sh` and `run-head.sh` start one machine each (edit the paths and the commit), `job-12-rounds.sh` is what runs there and holds the test files in itself; `jobsrc-*` are the same files unpacked. `jab.py` counts the rounds of both sides.
- `stress/j46renew`, `j46clean`, `j46gap`, `j46slow`: the repair of two lines, the clean-up, the kept messages and the slow cases at one commit. `compare/start46.sh <commit>` starts the first three.
- `compare/cmp46.py`: compares a change's own lines over two bases.
- `codex-15397/kill.ts`: shows that the socket of the local interface stays after a kill.
- `approve20752b.md`: the text of the approval of #20752, with two gaps.

Runs: head 0788b130: 20270102T023015Z-0788b130d2c4-5dd1, 20270102T024651Z-0788b130d2c4-7d56, 20270102T030612Z-0788b130d2c4-8636, 20270102T032505Z-0788b130d2c4-ea7e, 20270102T032505Z-0788b130d2c4-02d0, 20270102T034205Z-0788b130d2c4-5e2a (4 CPUs), 20270102T034204Z-0788b130d2c4-eec4 (8 CPUs), 20270102T035900Z-0788b130d2c4-937e, 20270102T035903Z-0788b130d2c4-8965, 20270102T040000Z-0788b130d2c4-e66d, 20270102T035900Z-0788b130d2c4-b725.
Base 0d920025: 20270102T035902Z-0d9200258ee9-7037, 20270102T035903Z-0d9200258ee9-8536, 20270102T035903Z-0d9200258ee9-692d, 20270102T035909Z-0d9200258ee9-8cc4 (its round 3 shows the long waits and two cases without a result).
