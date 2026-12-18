#!/usr/bin/env bash
# A stand-in for docker, for browser-job.test.ts's `--via local` runs of browser-job.sh. Each call
# appends "docker <arguments>" to FAKE_CALLED. The run of the pod script writes what job/pod.sh
# leaves in the /work mount's out/ after a test run: FAKE_BEP as bep.json and a bazel-exit of 0,
# then prints its BJ-RESULT and BJ-DONE lines. The run that hands /work back (chown) does nothing.
echo "docker $*" >> "$FAKE_CALLED"
work='' previous=''
for argument in "$@"; do
  if [ "$previous" = -v ] && [ "${argument%:/work}" != "$argument" ]; then work=${argument%:/work}; fi
  previous=$argument
done
case " $* " in *" chown "*) exit 0 ;; esac
[ -n "$work" ] || { echo "docker stand-in: no -v <dir>:/work" >&2; exit 1; }
mkdir -p "$work/out"
cp "$FAKE_BEP" "$work/out/bep.json"
echo 0 > "$work/out/bazel-exit"
echo "BJ-RESULT bazel-exit=0 select-exit=none tested=2"
echo BJ-DONE
