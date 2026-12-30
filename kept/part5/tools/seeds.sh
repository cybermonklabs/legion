#!/bin/bash
# Runs on the build service: which seeds find each planted fault that a search must find, and what the form's own searches hold.
set -u
export QUINT_HOME=/tmp/qh; mkdir -p $QUINT_HOME/rust-evaluator-v0.8.0 /tmp/x
curl -fsSL -o /tmp/quint https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 && chmod +x /tmp/quint
curl -fsSL 'https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz' | tar xz -C $QUINT_HOME/rust-evaluator-v0.8.0
cp -r tests/models/way-a /tmp/m
one() { # <label> <fault or none> <file> <steps> <samples> <seed> <sed for init or -> <property>...
  local label=$1 fault=$2 file=$3 steps=$4 samples=$5 seed=$6 change=$7 d; shift 7; d=$(mktemp -d /tmp/x/d.XXXXXX)
  cp /tmp/m/*.qnt $d; cd $d
  [ $fault = none ] || sed -i -E "s/(pure val FAULT[^=]*= )\"[^\"]*\"/\1\"$fault\"/" way_a_fault.qnt
  [ "$change" = - ] || CHANGE=$change perl -0pi -e 's/  action init: bool = .*?(?=\n  action step)/  action init: bool = $ENV{CHANGE}/s' $file
  s=$(date +%s%N); /tmp/quint run $file --backend=rust --n-threads=1 --max-steps=$steps --max-samples=$samples --seed=$seed --invariants "$@" > out 2>&1; c=$?
  echo "SEED $label $fault seed=$seed samples=$samples exit=$c $(( ($(date +%s%N)-s)/1000000 )) ms $(grep -oE 'Found an issue \([^)]*\)|❌ \w+|No violation found \([^)]*\)|error: .{0,80}' out | tr '\n' ' ') states=$(grep -c '^\[State' out)"
  [ $fault != none ] || [ $c = 0 ] || { mkdir -p /tmp/keep; n=$(grep -oE '❌ \w+' out | head -1 | cut -c5-); [ -e /tmp/keep/$label-$n ] || { cp out /tmp/keep/$label-$n; echo "KEEP $label-$n $(gzip -9c out | base64 -w0)"; }; }
  cd /; rm -rf $d
}
export -f one
while IFS=$'\t' read -r -a a; do printf '%s\0' "$(printf '%q ' one "${a[@]}")"; done < /tmp/p/seeds | xargs -0 -P 12 -I{} bash -c '{}'
