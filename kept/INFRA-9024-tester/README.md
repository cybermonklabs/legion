Scratch of INFRA-9024's tester, kept for the move of the pod. Nothing here is meant for main.

- load-driver/: play.sh is the script of the run of go-v-load-driver (observe.sh stands in it too). judge.py, true.py, more.py and seen.py read the record that the driver writes: `python3 -I judge.py <record dir>`, `python3 -I seen.py <record dir> -- <observer's file>`.
- session-mail/: count.py counts the test results by name; breaks*.py break the library to see its tests fail.
- The records of the runs stand in the build bucket; each result on Dispatch names its run.
