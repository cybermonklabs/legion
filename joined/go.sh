# usage: go.sh <full commit>: the six checks, their controls and my scenes at a new head
H=$1; R=/legion/scratch/tmp/t8535b/runs; cd /legion/scratch/tmp/t8535b/joined; s=${H:0:8}
L=""; for t in rolescenarios:rolescenarios_test rolescenarios:rolescenarios_order_test rolescenarios:rolescenarios_private_test rolescenarios:rolescenarios_loss_test rolescenarios:rolescenarios_groups_test internal/roleservice:roleservice_test internal/roleservice/server:server_lost_cases_test modelreplay/roleservice:roleservice_test modelreplay/roleservice:formal_model_role_service_searches modelreplay/roleservice:formal_model_role_service_tests; do L="$L --bazel //packages/envoy/$t"; done
b64=$(tar cz *.go plant.py scenes.sh controls.sh | base64 -w0)
sh_job() { "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester $1" --cpus 8 --mem 16Gi --shm 2Gi --work-disk 48Gi --deadline 4200 --out $R/$1-$s.log --tail 3 --sh "mkdir -p /work/tmp/joined && echo $b64 | base64 -d | tar xz -C /work/tmp/joined && bash /work/tmp/joined/$1.sh" > $R/$1-$s.submit 2>&1; echo "$1 exit $?"; }
"$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester six" $L --out $R/six-$s.log > $R/six-$s.submit 2>&1 && echo "six exit 0" || echo "six exit $?" &
sh_job scenes & sh_job controls & wait
grep -ahE '^(SCENES|CONTROL|CONTROLS)|^ *--- FAIL' $R/scenes-$s.log $R/controls-$s.log | cut -c1-200; grep -ahoE 'run 2027[0-9A-Za-z-]+' $R/*-$s.submit | sort -u; grep -ahoE 'gs://[^ ]+artifacts.tar.gz' $R/six-$s.log $R/six-$s.submit | sort -u; tail -5 $R/six-$s.submit | cut -c1-250
