#!/bin/bash
# moves.sh <full commit> <log name> <seven|outage|all|targets…>: the move targets, then what each test.log says of stops, calls, repeats and bytes
T=$TMPDIR/i7055; R=$1; N=$2; shift 2
SEVEN="server_group_moves_test server_group_moves_without_a_listener_test server_group_move_small_test server_group_move_killed_early_test server_group_move_killed_late_test server_group_move_back_killed_early_test server_group_move_back_killed_late_test"
OUT="server_group_move_leader_stops_test server_group_move_listener_stands_still_test server_group_move_listener_stops_test server_group_move_mover_dies_test server_group_move_replica_stands_still_test server_group_move_replica_stops_test"
case "$1" in seven) shift; L="$SEVEN $*";; outage) shift; L="$OUT $*";; all) shift; L="$SEVEN $OUT $*";; *) L="$*";; esac
bash $T/cluster-move.sh $R $N $L | grep -vE 'the stop on|goroutine'
U=$(grep -ohE 'gs://[^ ",]*artifacts.tar.gz' $T/cluster/$N.out $T/cluster/$N.log | head -1); D=$T/art.$N; mkdir -p $D/x; gcloud storage cp "$U" $D/a.tgz >/dev/null 2>&1; tar -xzf $D/a.tgz -C $D/x
find $D/x -name test.log | sort | while read -r f; do echo "## $(echo $f | grep -oE 'server_group[a-z_]+' | head -1) pass $(grep -acP '^\x16?\s*--- PASS' $f) fail $(grep -acP '^\x16?\s*--- FAIL' $f)"
echo "   stops: $(grep -ahoE 'the stop on the way to the (service|listener) lasted [0-9.a-z]+' $f | awk '{print substr($8,1,3)":"$10}' | tr '\n' ' ')"
echo "   calls: $(grep -ahoE '[0-9]+ answers were "try again", and the longest call took [0-9.a-z]+' $f | awk '{print $1" refused, longest "$NF}' | tr '\n' ';') $(grep -ahoE '[0-9]+ calls met an outage' $f)"
echo "   again: $(grep -ahE 'got again(:| what)' $f | grep -v '\[\]$' | grep -o ' on ' | wc -l) messages;  bytes: $(grep -ahoE 'stores in memory hold [0-9]+' $f | awk '{print $NF}' | tr '\n' ' ')"
grep -ahE 'stood still for|accepted not|no longer|Error:|Messages:' $f | sed -E 's/^\s+([a-z_]+_test.go:[0-9]+: )?//' | cut -c1-260 | sort | uniq -c | head -12; done
