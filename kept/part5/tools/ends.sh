#!/bin/bash
# Runs on the build service: how each scripted run ends on its fault's copy: at a broken property (QNT508) or at a step that the copy refuses.
set -u
export QUINT_HOME=/tmp/qh; mkdir -p $QUINT_HOME/rust-evaluator-v0.8.0 /tmp/x
curl -fsSL -o /tmp/quint https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 && chmod +x /tmp/quint
curl -fsSL 'https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz' | tar xz -C $QUINT_HOME/rust-evaluator-v0.8.0
cp -r tests/models/way-a /tmp/m
one() { # <fault> <model> <property> <file> <match> <samples>
  local d; d=$(mktemp -d /tmp/x/d.XXXXXX); cp /tmp/m/*.qnt $d; cd $d
  sed -i -E "s/(pure val FAULT[^=]*= )\"[^\"]*\"/\1\"$1\"/" way_a_fault.qnt
  /tmp/quint test $4 --backend=rust --match="$5" --max-samples=$6 > out 2>&1; c=$?
  echo "END $1 $2 $3 exit=$c codes=$(grep -oE 'QNT[0-9]+' out | sort | uniq -c | tr -s ' \n' ' ') | $(grep -E '^ +(at |[0-9]+: )' out | sed -E 's/^ +//; s#/tmp/x/d\.[A-Za-z0-9]+/##' | cut -c1-230 | tr '\n' ' ')"
  cd /; rm -rf $d
}
export -f one
while IFS=$'\t' read -r -a a; do printf '%s\0' "$(printf '%q ' one "${a[@]}")"; done < /tmp/p/seeds | xargs -0 -P 13 -I{} bash -c '{}'
