#!/usr/bin/env bash
# usage: result.sh <name>: one read of a job that submit.sh sent: its state, and once it has ended its last lines and its stored files (runs/<name>/art)
set -euo pipefail; cd "$(dirname "$0")"; d=runs/$1; job=$(cat "$d/jobname")
k="timeout 40 kubectl -n builds --context gke_theorem-agent-infra_us-central1_theorem"
$k-multikueue get job "$job" -o json >"$d/job.json"
read -r run state < <(python3 -I -c 'import json,sys; j=json.load(open(sys.argv[1])); e=j["spec"]["template"]["spec"]["containers"][0]["env"]; print(next(x["value"] for x in e if x["name"]=="RT_RUN"), ",".join(c["type"] for c in j["status"].get("conditions",[]) if c["status"]=="True") or "running")' "$d/job.json")
echo "$job $run $state"; case $state in *Complete*|*Failed*) ;; *) exit 0 ;; esac
chmod -R u+w "$d/art" 2>/dev/null || true; rm -rf "$d/art"; mkdir "$d/art"
token=$(timeout 200 gcloud auth print-access-token 2>/dev/null)
printf 'header = "Authorization: Bearer %s"\n' "$token" | curl -sS --fail --max-time 120 -K - -o "$d/art.tar.gz" "https://storage.googleapis.com/storage/v1/b/theorem-build-io-us-central1/o/results%2Flegion%2F$run%2Fartifacts.tar.gz?alt=media"
tar -xzf "$d/art.tar.gz" -C "$d/art"; find "$d/art" -type f | cut -c1-150 | head -40
$k-us-central1 logs "job/$job" -c test --tail=400 >"$d/job.log" 2>/dev/null || echo "no log left"; grep -aE '^== |FAILED|TIMEOUT|^Executed|\.go:[0-9]+:[0-9]+:' "$d/job.log" | cut -c1-200 | tail -50
