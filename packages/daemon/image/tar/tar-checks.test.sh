#!/usr/bin/env bash
# tar-checks.test.sh TAR OPENAT2_ENOSYS TAR_CHECK TAR_STRESS: the worker image's tar checks, run
# with the tar binary TAR on the host that runs the test, as the user who runs it. Each argument is
# a path from the runfiles root.
#
# In this order, each of which must exit 0:
#   tar-check.sh --imports TAR                          TAR can call no C library's openat2
#   tar-check.sh TAR kernel tar-checks-kernel           the commands and jail cases where the
#                                                       kernel answers openat2
#   tar-stress.sh TAR 2000 2 tar-checks-stress          extrac31's two-archive case 2000 times
#                                                       while 2 processes rename files
#   OPENAT2_ENOSYS run sh tar-check.sh TAR enosys tar-checks-enosys
#                                                       the same cases where openat2 answers ENOSYS
# The kernel runs need a kernel that answers openat2: tar-check.sh and tar-stress.sh exit 3 on one
# that does not, which fails this test, since its result then says nothing of the host it names in
# its key (LEGION_ID_KERNEL). It exits 0 when all four pass, and otherwise with the first failing
# one's status; 2 for a wrong argument.
set -u

if [ "$#" -ne 4 ]; then
  echo "usage: tar-checks.test.sh TAR OPENAT2_ENOSYS TAR_CHECK TAR_STRESS" >&2
  exit 2
fi
# tar-check.sh and tar-stress.sh run TAR and OPENAT2_ENOSYS from a folder of their own.
abs() {
  case $1 in
  /*) printf '%s\n' "$1" ;;
  *) printf '%s/%s\n' "$PWD" "$1" ;;
  esac
}
tar_bin=$(abs "$1")
OPENAT2_ENOSYS=$(abs "$2")
export OPENAT2_ENOSYS
tar_check=$3
tar_stress=$4

run() {
  echo "tar_checks_test: $*"
  "$@"
  status=$?
  if [ "$status" -ne 0 ]; then
    echo "tar_checks_test: exit $status: $*"
    exit "$status"
  fi
}

run sh "$tar_check" --imports "$tar_bin"
run sh "$tar_check" "$tar_bin" kernel tar-checks-kernel
run sh "$tar_stress" "$tar_bin" 2000 2 tar-checks-stress
run "$OPENAT2_ENOSYS" run sh "$tar_check" "$tar_bin" enosys tar-checks-enosys
echo "tar_checks_test: pass"
