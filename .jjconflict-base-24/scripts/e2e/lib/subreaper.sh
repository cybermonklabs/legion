# shellcheck shell=bash
case ${LEGION_E2E_SUBREAPER:-} in
  "$$ "*) ;;
  *)
    if [ -f "$0" ] && [ "$(python3 -I -c 'print("ok")' 2>/dev/null)" = ok ]; then
      exec python3 -I "${BASH_SOURCE[0]%.sh}.py" "$BASH" "-${-//[^x]/}" "$0" "$@"
    fi
    ;;
esac
