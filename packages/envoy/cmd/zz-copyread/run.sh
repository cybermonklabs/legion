#!/usr/bin/env bash
# The visit's only command. Reads two input files and the database of DATABASE_URL, writes two files.
set -u
umask 077
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd) || exit 10
cd -- "$here" || exit 10
sha256sum --check --status SHA256SUMS || exit 11
root=${COPY_ROOT:-/copy}
in=$root/walks7284-in out=$root/results/walks7284
mkdir -p -- "$out" || exit 12
timeout --signal=TERM --kill-after=20 2400 \
  ./copyread "$in/vectors.jsonl" "$in/args.jsonl" words.txt "$out/numbers.jsonl" "$out/failures.jsonl" >/dev/null 2>&1
