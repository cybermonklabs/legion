SCENARIO_GROUP=airlock; set -euo pipefail
head=$(git rev-parse HEAD)
baseline=5106334ce2ec4e9d770f17423d9f5e7df163e91b
: "${BROKER_TEST_DATABASE_URL:?The runner must supply its dedicated Postgres server}"
run_root=$(mktemp -d "$TMPDIR/revocation-proof.XXXXXX")
mkdir -p /work/results "$run_root/bin" "$run_root/download" "$run_root/tools"
if ! command -v patch >/dev/null; then
  (cd "$run_root/download" && apt-get download patch=2.8-2+deb13u1 && dpkg-deb --extract patch_2.8-2+deb13u1_amd64.deb "$run_root/tools")
  export PATH="$run_root/tools/usr/bin:$PATH"
fi
for tool in go git jq psql curl patch tar; do command -v "$tool" >/dev/null; done
patch --version
export GOFLAGS=-p=2
go -C packages/envoy build -ldflags "-X main.buildCommit=$head" -o "$run_root/bin/cipherd" ./cmd/cipherd
git fetch --depth=1 origin "$baseline"
git worktree add --detach "$run_root/baseline" "$baseline"
GOWORK=off go -C "$run_root/baseline/packages/envoy" build -ldflags "-X main.buildCommit=$baseline" -o "$run_root/bin/cipherd-baseline" ./cmd/cipherd
export CIPHER_BINARY="$run_root/bin/cipherd" CIPHER_COMMIT="$head"
export CIPHER_BASELINE_BINARY="$run_root/bin/cipherd-baseline" CIPHER_BASELINE_COMMIT="$baseline"
case "${SCENARIO_GROUP:?}" in
  token-airlock) specs='tokens:none tokens:receipt-validity tokens:json-jws tokens:edge-gate-verify tokens:edge-trust-hint tokens:bucket-moves-back airlock:none airlock:baseline airlock:header-shim airlock:watch-16s production-proof:none production-proof:baseline' ;;
  tenfold) specs='tenfold:none tenfold:receipt-validity tenfold:shared-bucket tenfold:undercounted-peak tenfold:short-steady tenfold:introspect-503 tenfold:introspect-timeout' ;;
  airlock) specs='airlock:none airlock:baseline airlock:header-shim airlock:watch-16s' ;;
  tokens) specs='tokens:none tokens:receipt-validity tokens:json-jws tokens:edge-gate-verify tokens:edge-trust-hint tokens:bucket-moves-back production-proof:none production-proof:baseline' ;;
  *) exit 2 ;;
esac
status=0
for spec in $specs; do
  mode=${spec%%:*}
  control=${spec#*:}
  export REVOCATION_CHECK_SUMMARY="/work/results/$mode-$control.jsonl"
  if [[ $control == none ]]; then
    unset REVOCATION_CHECK_CONTROL
    expected=0
  else
    export REVOCATION_CHECK_CONTROL="$control"
    expected=1
  fi
  code=0
  bash packages/envoy/scripts/revocation-check.sh "$mode" >"/work/results/$mode-$control.log" 2>&1 || code=$?
  printf '%s %s\n' "$spec" "$code" | tee -a /work/results/exits.txt
  [[ $code == "$expected" ]] || status=1
  if [[ -s $REVOCATION_CHECK_SUMMARY ]]; then
    "$RT_STORE" put "$REVOCATION_CHECK_SUMMARY" "results/$mode-$control.jsonl"
  else
    status=1
  fi
  "$RT_STORE" put "/work/results/$mode-$control.log" "results/$mode-$control.log"
done
exit "$status"
