# n26/a-gen.sh: after x24, the generators, types, lints, vets and client tests of the join
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; C=$(cat mg13/join2)
"$LEGION_REMOTE_TEST" --ref "$C" --sh "$(cat n26/gen.sh)" --cpus 16 --cpu-request 14 --mem 48Gi --work-disk 96Gi --out n26/gen.txt --tail 80 --title "INFRA-10507 join: generators" > n26/gen.log 2>&1; echo "generators exit $? $(date -u +%H:%M)"
grep -aE '^[a-z0-9-]+ exit [0-9]+$' n26/gen.txt | tr '\n' ';'; echo; sed -n '/^generated files that differ/,/^#####/p' n26/gen.txt | head -30
grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' n26/gen.txt n26/gen.log | sort -u | head -2
if ! grep -q '^##### done' n26/gen.txt || grep -aE '^[a-z0-9-]+ exit [1-9]' n26/gen.txt || [ "$(sed -n '/^generated files that differ/,/^#####/p' n26/gen.txt | grep -c '|')" != 0 ]; then echo "not clean: the labels do not run"; exit 1; fi
touch n26/gen.clean
