#!/usr/bin/env bash
set -euo pipefail
scratch=/work/.tmp/infra9347-mp-phases.wEPEMDV3
logs=/work/.tmp/infra9347-multiprocess.M0R8lsJi
repo=/work/src/legion-wt/infra-9347-multiprocess-M0R8lsJi
for row in reconnect restart; do
  case $row in
    reconnect) stage='listener reconnect'; leaf='listener_reconnect' ;;
    restart) stage='process restart'; leaf='process_restart' ;;
  esac
  label="round2-control-schema-$row"
  status=0
  env "MP_CONTROL_STAGE=$stage" DISPATCH_MP_PREBUILT="$scratch/bad-schema-c1" \
    bash "$logs/local-cases.sh" "$logs" "$repo" "$label" '^TestTwoProcessesNeverAdmitAStaleSchemaWrite$' \
      "-overlay=$scratch/stale-stage.json" -parallel=1 || status=$?
  [[ $status == 1 ]]
  jq -re -s --arg leaf "$leaf" 'map(select((.Test // "" | endswith("/"+$leaf)) and (.Output // "" | test("accepted incompatible task metadata|the obsolete editor changed the live room")))) | if length == 2 then .[].Output else error("expected two functional failures at the planted stage") end' "$logs/$label.jsonl"
done
