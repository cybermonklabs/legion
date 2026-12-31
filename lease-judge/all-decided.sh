# all-decided.sh NAME DIR: builds my judge on the lease files of DIR as NAME, plays the known orders and the decided random ones.
D=/legion/scratch/tmp/t9024/plan360/endings/late; O=$D/../olds; (exec 9>/legion/scratch/tmp/t9024/build.lock; flock 9; bash $D/form.sh $2 $1) 2>&1 | tail -3
cd $O/part-a794700e13af/packages/envoy/nativeclient; timeout 400 $O/part-$1.test -test.v -test.run TestTheKnownOrders > $O/known-$1.txt 2>&1; echo "$1 known $(grep -ac '^ORDER' $O/known-$1.txt) named: $(grep -a '^ORDER' $O/known-$1.txt | grep -av '| $' | cut -d' ' -f2 | tr '\n' ' ')"; grep -a '^ORDER' $O/known-$1.txt | grep -av '| $' | cut -c1-240
python3 /tmp/fam2.py $1 | cut -c1-170
