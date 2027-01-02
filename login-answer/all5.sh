# all5.sh FROM: rows FROM..7 of part 5 in w-login, each with its stored faults, checked and shipped; stops where a check fails
cd /legion/scratch/tmp/impl/login-answer; from=$1; C=../w-login/packages/envoy/cmd/cipherd; N=../w-login/packages/envoy/internal/cipher/natslogin; B=../w-login/packages/envoy/internal/cipher/identity/boot
gate() { local bad=0 o; o=$(gofmt -l $C $N $B 2>&1); [ -z "$o" ] || { echo "gofmt: $o"; bad=1; }
  o=$(python3 -I imports.py $C/{main,connection_cut,natscallout_boot}.go $C/{natscallout_login,login_database_live,pod_audiences}_test.go $N/*.go $B/boot.go); [ -z "$o" ] || { echo "$o"; bad=1; }
  o=$(bash patch-check.sh); echo "$o"; if grep -q ^FAIL <<<"$o"; then mapfile -t f < <(sed -n 's/^FAIL \(.*\)\.patch:.*/\1/p' <<<"$o"); python3 repatch.py "$1" "$2" "${f[@]}"; o=$(bash patch-check.sh); echo "$o"; grep -q ^FAIL <<<"$o" && bad=1; fi; return $bad; }
base=refs/keep/login-start-3p
for r in 4 5 6 7; do new=refs/keep/login-start-r$r
  if [ $r -ge $from ]; then echo "=== row $r on $base"; { [ -e applied-row$r ] && rm applied-row$r || python3 row$r.py || exit 1; }; [ -e hand$r.py ] && { python3 mkfault.py hand$r.py || exit 1; }
    [ $r = 7 ] || gate $r $base || { echo "STOP at row $r"; exit 1; }; python3 deps.py cmd/cipherd internal/cipher/natslogin internal/cipher/identity/boot 2>&1 | tail -12
    bash ship5.sh login-start-r$r $base wip-start-r$r $PWD/m5-$r.txt || exit 1; fi; base=$new; done; echo "ALL DONE $(git -C ../w-lossj rev-parse $base)"
