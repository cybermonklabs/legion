#!/usr/bin/env bash
set -euo pipefail
candidate=$1
main=$2
part=$3
runner=$4
shift 4
scratch=$(dirname "$0")
[[ $candidate =~ ^[0-9a-f]{40}$ && $main =~ ^[0-9a-f]{40}$ ]]
[[ $part == go || $part == ts ]]
command=$(<"$scratch/inventory-arm.sh")
bash "$runner" --namespace builds-ossv --project infra --owner sjawhar --ref "$candidate" \
  --arch amd64 --class build-nosandbox --cpus 7 --mem 16Gi --request-limits \
  --work-disk 45Gi --deadline 1200 --expect-secs 600 --artifacts "/work/bun-timeout-helper-inventory-v2-$part" \
  --out "$scratch/cluster-$part.log" "$@" --sh "PART=$part; CANDIDATE=$candidate; MAIN_REF=$main; $command"
