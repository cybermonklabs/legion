#!/usr/bin/env bash
set -euo pipefail
phase=/work/.tmp/infra9347-mp-phases.wEPEMDV3
local=/work/.tmp/infra9347-multiprocess.M0R8lsJi
repo=/work/src/legion-wt/infra-9347-multiprocess-M0R8lsJi
for row in plain stamped; do
  if [[ $row == plain ]]; then unstamped=1; stamp=false; else unstamped=0; stamp=true; fi
  env "MP_MEASURE_UNSTAMPED=$unstamped" "DISPATCH_MP_PREBUILT=$phase/identity-$row" \
    bash "$local/local-cases.sh" "$local" "$repo" "identity-phase-$row" \
    '^TestAStagedKeyRotationAcrossThreeAppliesKeepsPeopleSignedIn$' "-overlay=$phase/phase-release-overlay.json" -parallel=1
  jq -ers --arg stamp "$stamp" '
    map(select((.Output // "") | contains("mp_phase_child stage=release-identity"))
        | .Output | capture("stamped=(?<stamped>true|false) duration_ns=(?<ns>[0-9]+) error=(?<status>[^ ]+)"))
    | if length==8 and all(.[]; .stamped==$stamp and (.status|startswith("<nil>")))
      then {fixture_stamped:$stamp,children:length,identity_wall_s:(map(.ns|tonumber/1e9)),total_s:(map(.ns|tonumber/1e9)|add)}
      else error("wrong fixture stamp or missing identity phase") end
  ' "$local/identity-phase-$row.jsonl"
done
