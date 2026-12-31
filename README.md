# Kept work of INFRA-9024's tester

This branch keeps work that no pull request has yet. Nothing builds from it, and nothing merges it.

- `session/`: the session mail runs with their judge, in two forms: on the codecs that the Go core's branch has, and on those of `main`. `runsfile.py` writes the shared file, and `port.py` makes the second form from the first.
- `roles/`: the role mail runs with the model of a holder who is gone or has handed the role back.
- `lease-judge/`: the judge of the lease part, its known orders and its random orders. `part_driver_test.go.txt` drives the part alone.
