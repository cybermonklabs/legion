# shellcheck shell=bash disable=SC2034  # the sourcing script uses these variables
# shellcheck disable=SC2016  # expanded by the pod's shell
role_shim_sh='
role=$1
shift
shim= last=
for d in "${proc_root:-/proc}"/[0-9]*; do
  [ "$d" != "$last" ] || continue
  last=$d
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = 1 ] || continue
  [ "$(tr "\0" "\n" 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] || continue
  if [ -n "$shim" ]; then
    echo "two worker-shims run in the namespaces of $role: $shim and ${d##*/}" >&2
    exit 1
  fi
  shim=${d##*/}
done
if [ -z "$shim" ]; then
  echo "no worker-shim runs in the namespaces of $role" >&2
  exit 1
fi
exec nsenter -t "$shim" -U --preserve-credentials -- "$@"
'
# shellcheck disable=SC2016  # expanded by the pod's shell
role_enter_sh='
role=$1
shift
init= last=
for d in "${proc_root:-/proc}"/[0-9]*; do
  [ "$d" != "$last" ] || continue
  last=$d
  tr "\0" "\n" 2>/dev/null <"$d/cmdline" | awk -v role="$role" "
    NR == 2 && \$0 != \"launcher\" { bad = 1; exit }
    NR == 3 && \$0 != \"role-init\" { bad = 1; exit }
    \$0 == \"--\" { exit }
    after && \$0 == role { found = 1 }
    { after = (\$0 == \"--role\") }
    END { exit bad || !found }" || continue
  if [ -n "$init" ]; then
    echo "two role-init processes of $role run in this container: ${init} and ${d##*/}" >&2
    exit 1
  fi
  init=${d##*/}
done
if [ -z "$init" ]; then
  echo "no role-init of $role runs in this container" >&2
  exit 1
fi
exec nsenter -t "$init" -U -m -p -i --preserve-credentials -- sh -c '"'$role_shim_sh'"' role-shim "$role" "$@"
'
