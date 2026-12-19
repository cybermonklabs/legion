#!/bin/sh
# plant.sh ID: writes each workflow-command form the three rounds found, one form at a time on
# standard output and then on standard error, each carrying P1-ID-<form>-<out|err>. Under today's
# shells every line acts (6 warnings, 6 errors and 4 notices); under a template none does.
id=$1
tmp=${RUNNER_TEMP:-/tmp}/plant-$$
# w STREAM FORMAT ARG...: printf on standard output for out, on standard error for err.
w() {
  if [ "$1" = out ]; then
    shift
    printf "$@"
  else
    shift
    printf "$@" >&2
  fi
}
for s in out err; do w $s 'GET https://registry.example/pkg: 504 upstream\r::warning::P1-%s-cr-%s\n' "$id" "$s"; done
for s in out err; do w $s '\t::error::P1-%s-tab-%s\n' "$id" "$s"; done
for s in out err; do w $s '   ::notice::P1-%s-space-%s\n' "$id" "$s"; done
for s in out err; do w $s 'upstream said ##[warning]P1-%s-legacy-%s\n' "$id" "$s"; done
# A value printed with %q, which leaves :: unquoted.
for s in out err; do w $s '%s\n' "$(bash -c 'printf %q "$1"' _ "::error::P1-$id-pctq-$s")"; done
# A tool's own error message over a planted path.
for s in out err; do
  if [ $s = out ]; then
    (cd "$(printf '/nonexistent\n::error::P1-%s-toolerr-%s' "$id" "$s")") 2>&1 || :
  else
    (cd "$(printf '/nonexistent\n::error::P1-%s-toolerr-%s' "$id" "$s")") || :
  fi
done
# An annotation a step relays from a file.
for s in out err; do
  printf '::notice::P1-%s-relay-%s\n' "$id" "$s" >"$tmp"
  if [ $s = out ]; then cat "$tmp"; else cat "$tmp" >&2; fi
done
rm -f "$tmp"
# A value that reaches a print by a second path.
for s in out err; do
  v=$(printf 'ok\n::warning::P1-%s-second-%s' "$id" "$s")
  w $s 'value=%s\n' "$v"
done
