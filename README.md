Test drivers of INFRA-10507's tester (task floor-drops, #20221). Not for merge.
t/scratch.sh and t/push.sh make a scratch commit of a head with the two-build tests; t/gated.sh launches them; t/read.sh reads a run.
j/ holds the same for the join with the train's group, with the restore case.
rf/push.sh and rf/launch.sh do the same for the proof that runs a released key fill step by step.
runs.txt names each cluster run. results.md holds the results at the present head. The whole evidence is the file tester-7-tests-scripts-evidence.tar.gz on the issue in Dispatch.
