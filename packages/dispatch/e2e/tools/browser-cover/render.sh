#!/usr/bin/env bash
# render.sh <sha> <real|stub> <shard> <shards> [deadline seconds]: print one browser-cover Job
# (pod.sh says what it runs). From the environment: BS_FILTER (a regex of spec paths; empty runs
# every spec of the stack), BS_RUN_TIMEOUT (seconds the suite may take, default 3000), BS_CPU
# (default 8) and BS_MEM (default 32Gi); and, required, BS_NAMESPACE (the build namespace),
# BS_STORAGE_CLASS (the storage class of the work volume) and BS_LABEL_DOMAIN (the build farm's
# label domain).
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
sha=${1:?usage: render.sh <sha> <real|stub> <shard> <shards> [deadline]} stack=${2:?} shard=${3:?} shards=${4:?}
deadline=${5:-5400}
[[ $sha =~ ^[0-9a-f]{40}$ && $stack =~ ^(real|stub)$ && $shard =~ ^[1-9][0-9]*$ && $shards =~ ^[1-9][0-9]*$ && $deadline =~ ^[0-9]+$ ]] \
  || { echo "render.sh: arguments are not <40-hex sha> <real|stub> <shard> <shards> [deadline]" >&2; exit 2; }
filter=${BS_FILTER:-} run_timeout=${BS_RUN_TIMEOUT:-3000} cpu=${BS_CPU:-8} mem=${BS_MEM:-32Gi}
filter_shape='^[A-Za-z0-9_./|()^$*+?-]*$'
[[ $filter =~ $filter_shape && $run_timeout =~ ^[0-9]+$ && $cpu =~ ^[0-9]+$ && $mem =~ ^[0-9]+Gi$ ]] \
  || { echo "render.sh: BS_FILTER, BS_RUN_TIMEOUT, BS_CPU or BS_MEM is not of the shape the manifest takes" >&2; exit 2; }
namespace=${BS_NAMESPACE:-} storage_class=${BS_STORAGE_CLASS:-} label_domain=${BS_LABEL_DOMAIN:-}
[ -n "$namespace" ] || { echo "render.sh: set BS_NAMESPACE to the build namespace the Job runs in" >&2; exit 2; }
[ -n "$storage_class" ] || { echo "render.sh: set BS_STORAGE_CLASS to the storage class of the Job's work volume" >&2; exit 2; }
[ -n "$label_domain" ] || { echo "render.sh: set BS_LABEL_DOMAIN to the build farm's label domain" >&2; exit 2; }
dns_name='^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$'
[[ $namespace =~ $dns_name && $storage_class =~ $dns_name && $label_domain =~ $dns_name ]] \
  || { echo "render.sh: BS_NAMESPACE, BS_STORAGE_CLASS or BS_LABEL_DOMAIN is not of the shape the manifest takes" >&2; exit 2; }
session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
title="legion Dispatch browser lane coverage per row (BrowserSelect)"
# The plants are kept as <name>.plant, so this repository's TypeScript program and Go census read
# none of them here: their imports resolve only in the checkout the pod copies them into. The
# pod receives each under its own name.
plants=$(tar -C "$here/plant" --transform 's/\.plant$//' -czf - $(cd "$here/plant" && ls) | base64 -w0)
BS_S1=$sha BS_S2=$stack BS_S3=$shard BS_S4=$shards BS_D=$deadline BS_F=$filter BS_RT=$run_timeout BS_SE=$session \
BS_TI=${title//\'/\'\'} BS_PL=$plants BS_C=$cpu BS_M=$mem BS_NS=$namespace BS_SC=$storage_class BS_LD=$label_domain \
  awk -v pod="$here/pod.sh" '
    function swap(s, token, value,   i, r) {
      r = ""
      while ((i = index(s, token)) > 0) { r = r substr(s, 1, i - 1) value; s = substr(s, i + length(token)) }
      return r s
    }
    $0 == "@POD_SH@" {
      while ((getline line < pod) > 0) print (line == "" ? "" : "          " line)
      close(pod)
      next
    }
    {
      $0 = swap($0, "@SHA@", ENVIRON["BS_S1"])
      $0 = swap($0, "@STACK@", ENVIRON["BS_S2"])
      $0 = swap($0, "@SHARD@", ENVIRON["BS_S3"])
      $0 = swap($0, "@SHARDS@", ENVIRON["BS_S4"])
      $0 = swap($0, "@DEADLINE@", ENVIRON["BS_D"])
      $0 = swap($0, "@FILTER@", ENVIRON["BS_F"])
      $0 = swap($0, "@RUN_TIMEOUT@", ENVIRON["BS_RT"])
      $0 = swap($0, "@SESSION@", ENVIRON["BS_SE"])
      $0 = swap($0, "@TITLE@", ENVIRON["BS_TI"])
      $0 = swap($0, "@PLANTS@", ENVIRON["BS_PL"])
      $0 = swap($0, "@CPU@", ENVIRON["BS_C"])
      $0 = swap($0, "@MEM@", ENVIRON["BS_M"])
      $0 = swap($0, "@NAMESPACE@", ENVIRON["BS_NS"])
      $0 = swap($0, "@STORAGE_CLASS@", ENVIRON["BS_SC"])
      $0 = swap($0, "@LABEL_DOMAIN@", ENVIRON["BS_LD"])
      print
    }
  ' "$here/job.template.yaml"
