#!/usr/bin/env bash
# A fake kubectl for deploy/deploy.sh's calls alone (test/deploy-configmap.test.mjs copies it to PATH as kubectl).
# Its objects are files under $FAKE_KUBE: job, job_spec, job_failed, pod, running (the server container's
# .code.sha256), effective (the build token source the running server loaded, as it reports it in
# /opt/codegraph-query/.build.token.source; absent: a server that reports none), source_env (the Job's
# CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE, which wins over the mounted build.token.source at each start), cm/<key> (the live
# ConfigMap's data), mount_frozen (a code.sha256 the mount keeps: the kubelet never swaps it; else the pod mounts the
# live ConfigMap at once). $FAKE_KUBE/log gets every call (CALL <args>) and each change (APPLY-CONFIGMAP <its
# code.sha256>, RESTART <the code the container then runs>). Any other call exits 97.
set -euo pipefail
s=$FAKE_KUBE
printf 'CALL %s\n' "$*" >> "$s/log"
args=()
while [ $# -gt 0 ]; do
  case $1 in
    --context | --namespace) shift 2 ;;
    --context=* | --namespace=*) shift ;;
    *) args+=("$1"); shift ;;
  esac
done
set -- "${args[@]}"
val() { if [ -f "$s/$1" ]; then printf '%s' "$(< "$s/$1")"; fi; }
has() { local a; for a in "${@:2}"; do [ "$a" = "$1" ] && return 0; done; return 1; }
mounted() { if [ -f "$s/mount_frozen" ]; then val mount_frozen; else val cm/code.sha256; fi; }
jp=''
for a in "$@"; do case $a in jsonpath=*) jp=${a#jsonpath=} ;; esac; done
case "$1 ${2:-}" in
  "create configmap")
    printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\ndata:\n' "$3"
    for a in "$@"; do
      case $a in --from-literal=*) kv=${a#--from-literal=}; printf '  %s: %s\n' "${kv%%=*}" "${kv#*=}" ;; esac
    done
    ;;
  "label --local") cat ;;
  "apply --server-side")
    has --dry-run=server "$@" && exit 0
    prev=''
    for a in "$@"; do
      if [ "$prev" = -f ] && [[ $(< "$a") == *"kind: ConfigMap"* ]]; then
        rm -rf "$s/cm"
        mkdir "$s/cm"
        while IFS= read -r line; do
          if [[ $line =~ ^\ \ ([A-Za-z0-9._-]+):\ (.*)$ ]]; then printf '%s' "${BASH_REMATCH[2]}" > "$s/cm/${BASH_REMATCH[1]}"; fi
        done < "$a"
        printf 'APPLY-CONFIGMAP %s\n' "$(val cm/code.sha256)" >> "$s/log"
      fi
      prev=$a
    done
    ;;
  "get job")
    case $jp in
      *metadata.name*) val job ;;
      *annotations*) val job_spec ;;
      *Failed*) val job_failed ;;
      *) echo "fake kubectl: get job $jp" >&2; exit 97 ;;
    esac
    ;;
  "get pods")
    if has --field-selector=status.phase=Running "$@"; then val pod; else printf 'NAME\n%s\n' "$(val pod)"; fi
    ;;
  "get pod") printf True ;;
  "get configmap")
    out='' t=$jp
    while [[ $t =~ ^([^{]*)\{\.data\.([^}]*)\}(.*)$ ]]; do
      out+=${BASH_REMATCH[1]}$(val "cm/${BASH_REMATCH[2]//\\/}")
      t=${BASH_REMATCH[3]}
    done
    printf '%s' "$out$t"
    ;;
  "exec "*)
    while [ "$1" != -- ]; do shift; done
    shift
    case "$*" in
      "cat /opt/codegraph-query/.code.sha256") val running ;;
      "cat /opt/codegraph-query/.build.token.source")
        [ -f "$s/effective" ] || { echo "cat: /opt/codegraph-query/.build.token.source: No such file or directory" >&2; exit 1; }
        val effective
        ;;
      "cat /code-archive/code.sha256") mounted ;;
      "cat /code-archive/"*) val "cm/${2#/code-archive/}" ;;
      "kill -TERM 1")
        mounted > "$s/running"
        # The new server process loads its build token source as src/config.mjs does: the Job's variable, else the
        # mounted build.token.source, else secret.
        if [ -f "$s/source_env" ]; then val source_env; elif [ -f "$s/cm/build.token.source" ]; then val cm/build.token.source; else printf secret; fi > "$s/effective"
        printf 'RESTART %s\n' "$(val running)" >> "$s/log"
        ;;
      *) echo "fake kubectl: exec $*" >&2; exit 97 ;;
    esac
    ;;
  *) echo "fake kubectl: no fake for: $*" >&2; exit 97 ;;
esac
