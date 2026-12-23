#!/usr/bin/env bash
# render.sh: print the Job manifest with pod.sh and the shared browser runtime script in its
# arguments. browser-job.sh sets every variable below; each value render.sh substitutes is held
# to the shape the manifest takes, so no value can end a YAML scalar early.
#   BJ_IMAGE, BJ_OPTIONS        ci.yaml's &browser-image and &browser-options at the commit
#   BJ_NAMESPACE, BJ_LABEL_DOMAIN, BJ_CLASS, BJ_RUNTIME_CLASS, BJ_BUCKET   the catalog's values;
#                               an empty BJ_RUNTIME_CLASS leaves runtimeClassName out (no sandbox)
#   BJ_OWNER, BJ_PROJECT, BJ_SESSION, BJ_TITLE   the Job's owner, project, session and its title
#   BJ_DEADLINE, BJ_CPU, BJ_MEM, BJ_DISK          seconds, cores, and memory and claim in Gi
#   BJ_COMMIT, BJ_TARGETS, BJ_BUILD             the run (pod.sh says what each does)
#   BJ_PATCH, BJ_SELECT, BJ_CACHE_SAVE            0 or 1
#   BJ_CACHE, BJ_CACHE_OBJECT, BJ_PATCH_OBJECT, BJ_OUT_OBJECT   names, each empty where unused
#   BJ_RUN                      the run's name, the Job's browser-job-run label
#   BJ_RUNTIME_INPUTS_SCRIPT    path to the launcher's copy of the shared runtime script; its text
#                               goes into the args, indented as pod.sh's is
# Exit 0 with the manifest on stdout, 2 naming the first value of another shape or an unreadable
# BJ_RUNTIME_INPUTS_SCRIPT.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

label='(@[A-Za-z0-9_.~+-]*)?//[A-Za-z0-9_./+=,@~-]*(:[A-Za-z0-9_./+=,@~-]+)?'
check() {
  local name=$1 shape=$2
  [[ ${!name-} =~ ^${shape}$ ]] || { echo "render.sh: $name '${!name-}' is not of the shape the manifest takes" >&2; exit 2; }
}
check BJ_IMAGE '[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+@sha256:[0-9a-f]{64}'
check BJ_OPTIONS '[A-Za-z0-9 =:/._,-]*'
check BJ_NAMESPACE '[a-z0-9-]+'
check BJ_LABEL_DOMAIN '[a-z0-9.-]+'
check BJ_CLASS '[a-z0-9-]+'
check BJ_RUNTIME_CLASS '[a-z0-9-]*'
check BJ_BUCKET '[a-z0-9._-]*'
check BJ_OWNER '[a-z0-9-]+'
check BJ_PROJECT '[a-z0-9-]+'
check BJ_SESSION '[0-9a-f-]*'
check BJ_TITLE "[^'\"\\\\[:cntrl:]]*"
check BJ_DEADLINE '[1-9][0-9]*'
check BJ_CPU '[1-9][0-9]*'
check BJ_MEM '[1-9][0-9]*Gi'
check BJ_DISK '[1-9][0-9]*Gi'
check BJ_COMMIT '[0-9a-f]{40}'
check BJ_TARGETS "${label}( ${label})*"
check BJ_BUILD "(${label}( ${label})*)?"
check BJ_PATCH '[01]'
check BJ_SELECT '[01]'
check BJ_CACHE_SAVE '[01]'
check BJ_CACHE '[A-Za-z0-9._-]*'
check BJ_CACHE_OBJECT '[A-Za-z0-9._/-]*'
check BJ_PATCH_OBJECT '[A-Za-z0-9._/-]*'
check BJ_OUT_OBJECT '[A-Za-z0-9._/-]*'
check BJ_RUN 'bj-[0-9a-z-]{1,60}'

[ -r "${BJ_RUNTIME_INPUTS_SCRIPT:-}" ] || { echo "render.sh: BJ_RUNTIME_INPUTS_SCRIPT must name a readable file" >&2; exit 2; }

awk -v pod="$here/pod.sh" '
  BEGIN {
    n = split("IMAGE OPTIONS NAMESPACE LABEL_DOMAIN CLASS RUNTIME_CLASS BUCKET OWNER PROJECT SESSION TITLE DEADLINE CPU MEM DISK COMMIT TARGETS BUILD PATCH SELECT CACHE_SAVE CACHE CACHE_OBJECT PATCH_OBJECT OUT_OBJECT RUN", names, " ")
  }
  function swap(s, token, value,   i, r) {
    r = ""
    while ((i = index(s, token)) > 0) { r = r substr(s, 1, i - 1) value; s = substr(s, i + length(token)) }
    return r s
  }
  $0 == "@POD_SH@" || $0 == "@RUNTIME_INPUTS_SH@" {
    script = $0 == "@POD_SH@" ? pod : ENVIRON["BJ_RUNTIME_INPUTS_SCRIPT"]
    while ((getline line < script) > 0) print (line == "" ? "" : "          " line)
    close(script)
    next
  }
  {
    if (index($0, "runtimeClassName: @RUNTIME_CLASS@") > 0 && ENVIRON["BJ_RUNTIME_CLASS"] == "") next
    for (k = 1; k <= n; k++) $0 = swap($0, "@" names[k] "@", ENVIRON["BJ_" names[k]])
    print
  }
' "$here/job.template.yaml"
