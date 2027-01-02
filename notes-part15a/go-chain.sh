d=/legion/scratch/tmp/impl/part15a
S=44f6a7ec3149c3419dca6e0af02b12b10650d811
echo "== red"; bash $d/go-red2.sh a5592a462e9231b07d03d85fb32fe7a8ca42e2c9
echo "== stored faults"; bash $d/go-mutants.sh $S
echo "== all labels"; bash $d/go-6.sh $S
