#!/usr/bin/env bash
# .github/scripts/quint-check.sh <kind> <argument>... [<option>]...
#
# One check of a Quint model, as one step of the model's CI job or of a deep part runs it: every Quint model's
# steps call this script, one call and one check per step, and the model's README gives the same call for a
# person. Run it from the model's directory, as the steps do, or name the module by its path. After the kind, a
# word that begins with -- is an option, and every other word is an argument, in the order the kind lists.
#
#   typecheck <module.qnt>
#       `quint typecheck <module.qnt>`. Passes on Quint's exit 0.
#   test <module.qnt> --samples <n> [--seed <seed>]
#       `quint test --seed <seed> --max-samples <n> <module.qnt>`, the module's own tests. Passes on Quint's exit 0,
#       which it gives only where a test ran and every test passed.
#   hold <module.qnt> --samples <n> --steps <n> [--seed <seed>] <property>...
#       One simulator run of every property together, each a definition's name: `quint run --seed <seed>
#       --max-samples <n> --max-steps <n> --n-threads=1 --invariants <property>... --out <file> --out-itf <file>
#       <module.qnt>`. Passes only where the `status` of --out is `ok`.
#   violate <module.qnt> --samples <n> --steps <n> [--seed <seed>] [--tlc-fallback [--heap <size>] [--workers <n>]]
#           <property>
#       One simulator run of one property that must break: a definition's name, or an expression such as
#       'not(<witness>)', so that a witness must be reached. The same `quint run`, with --invariant=<property>.
#       Passes only where the `status` of --out is `violation`. `ok` is no verdict: a sampled search that finds no
#       trace shows nothing about whether one exists. Without --tlc-fallback it fails the check. With it, TLC
#       decides, through the same TLC run as the tlc kind (below) on the module transpiled with
#       --invariant=<property>, which passes only on TLC's exit 12 and keeps TLC's trace of the violation at
#       $RUNNER_TEMP/traces/<model>-violate-<property>-tlc.json.
#   tlc <hold|violation> [--temporal] <module.qnt> <trace file> <property>... [--heap <size>] [--workers <n>]
#       TLC's own command on the module Quint transpiles (below), for bounds the simulator cannot reach, keeping
#       TLC's trace of a violation at <trace file>. `violation` names exactly one property. Each property is an
#       invariant, or with --temporal a temporal property, which TLC then checks apart from every invariant.
#   verify <hold|violation> <module.qnt> <property> --steps <n> --heap <size> --timeout <seconds>
#       Bounded Apalache verification. Zero steps is meaningful. Each invocation owns its server.
#   All kinds accept --main. The simulator, TLC and verify also accept --init and --step.
#   --timeout bounds one checker command. --transpile-timeout separately bounds TLC's translation.
#   --allow-violation <reason> accepts a clean observation or its own counterexample, and records which.
#   MODEL_RESULT names an optional JSON result. MODEL_BASELINES is a JSON array of same-run result paths.
#   MODEL_CHECKPOINT_DIR, MODEL_STEP_ID and MODEL_DEADLINE connect native commands to build Job continuation.
#   Every call writes verdict=pass|fail|none and result_kind to GITHUB_OUTPUT. An undecided check fails.
#
# Quint exits 1 for a violation and for an error alike, so hold and violate read Quint's verdict from the `status`
# of its --out JSON with jq. Any other status fails the check, and so does none, which is what a load or typecheck
# error writes; the script names the status it read, and prints Quint's message and errors. Quint's --out does not
# say which of several properties broke: the last state of the trace is one where at least one does not hold.
#
# Simulator runs take one thread, so a seed alone replays a run. Where --seed is not given, the script draws a new
# 64-bit seed from /dev/urandom, prints it and passes it, since Quint 0.35.0 prints a run's seed only where the run
# finds a violation. With --seed, Quint's --max-samples defaults to 1, so --samples is required, and --steps with
# it for a run. To replay a run, pass the seed its log prints as --seed.
#
# On a violation, hold and violate print each state of the run's trace (--out-itf, in the Informal Trace Format)
# and keep it at $RUNNER_TEMP/traces/<model>-hold-<property>-<seed>.itf.json where hold is given one property,
# at $RUNNER_TEMP/traces/<model>-hold-<seed>.itf.json where it is given several, since one run of several does not
# say which broke, or at $RUNNER_TEMP/traces/<model>-violate-<property>-<seed>.itf.json, each run of the property's
# characters other than letters, digits and _ made one -, and print that path; a run that breaks nothing leaves no
# file there. $TMPDIR, else /tmp, stands in for an unset RUNNER_TEMP. Where GITHUB_OUTPUT is set, test, hold and
# violate write `seed=<seed>` to it, and hold and violate `itf=<that path>`, so that a later step can name and
# upload the trace.
#
# A TLC run transpiles the main module once, `quint compile --target=tlaplus --main <module> --invariant
# <invariant>`, which calls the Apalache command that `quint verify --backend=tlc` calls and writes the same TLA+.
# The module's name is its file's name, as Quint's default `--main` takes it. The tlc kind passes `--invariant true`,
# which leaves Quint's own `q_inv` out, and each property it checks is a definition of the module by its own name;
# violate's fallback passes its property, which Quint writes as `q_inv`. The script writes a wrapper module that
# extends the transpiled one, and the wrapper's .cfg beside it: `INIT q_init`, `NEXT q_step`, and one `INVARIANT`
# line for each property of the tlc kind, so that TLC's message names the property that broke, or with --temporal
# one `PROPERTY` line for each and no `INVARIANT` line, so that a broken invariant cannot stand for a temporal
# property's break, or the one line `INVARIANT q_inv` for the fallback. Then it runs TLC from Apalache's jar:
#   java -Xmx<heap> -Xss515m -cp <apalache.jar> tlc2.TLC -deadlock -workers <n> -metadir <dir> \
#     -dumpTrace json <trace file> <wrapper>
# and prints TLC's own output, the count of distinct states and the time. TLC's exit statuses are those of
# tlc2.output.EC.ExitStatus (https://github.com/tlaplus/tlaplus, tlatools/org.lamport.tlatools/src/tlc2/output/EC.java).
# A clean hold needs SUCCESS 0 and a completed, nonempty search. An invariant counterexample needs 12.
# A single temporal PROPERTY can fail with 13, or with 12 when TLC checks its always-conjunct as an
# implied invariant. The wrapper checks no unrelated invariant, so either is that property's counterexample.
# Assumption, assertion, deadlock and tool errors decide nothing.
# The script runs TLC itself rather than through `quint verify --backend=tlc`, whose --out conflates exits 10 to 14.
# On a violation, TLC prints the trace in its output, which passes through to the log, and writes it as JSON to
# the trace file (TLC's -dumpTrace json), which stays at that path; the script names that path. A run that breaks
# nothing leaves no trace file. The trace file's path is made absolute, since TLC writes it relative to the
# directory Java runs in.
#
# TLC runs Java, which runs only in CI or in a build Job, since no pod holds a JDK. The tlc kind, and violate's
# --tlc-fallback where the simulator gives no verdict, refuse to run without the settings that
# `.github/actions/install-model-tools/install.sh --java <tools dir>` prints (QUINT_HOME, JAVA_HOME and
# APALACHE_VERSION) in the environment. Both put $JAVA_HOME/bin first on PATH, since Quint runs Apalache's server
# as the `java` that PATH finds, and both transpile through the Apalache server that answers on localhost:8822,
# which a step before them starts, or else through a server Quint starts itself. TLC's bounds are a heap of 12G
# and 4 workers, for GitHub's runner of 4 CPUs and 16 GB, unless --heap and --workers say otherwise.
#
# Quint is $QUINT where it is set, else the quint on PATH, as install.sh and its action give it. The script prints
# each Quint and TLC command it runs before it runs it, then the jq read of Quint's verdict, and the verdict.
# Exit 0: the check passed. Exit 1: it failed, or a tool failed. Exit 2: the arguments or the environment, each
# refusal naming its cause.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
verdict=none result_kind=not_run observation=''
finish() {
  local code=$?
  trap - EXIT
  if [[ $verdict == none && $result_kind == completed ]]; then result_kind=infrastructure; fi
  if [[ -n ${GITHUB_OUTPUT-} ]]; then
    printf 'verdict=%s\nresult_kind=%s\nobservation=%s\n' "$verdict" "$result_kind" "$observation" >>"$GITHUB_OUTPUT"
  fi
  if [[ -n ${MODEL_RESULT-} ]]; then
    python3 "$script_dir/model-results.py" record "$MODEL_RESULT" "$verdict" "$result_kind" "$observation" "${seed-}" || code=1
  fi
  if [[ -n ${work-} && -d $work ]]; then rm -rf -- "$work"; fi
  [[ $verdict != none || $code != 0 ]] || code=1
  exit "$code"
}
trap finish EXIT
decide() { verdict=$1; result_kind=$2; }

say() { printf 'quint-check.sh: %s\n' "$*"; }
refuse() {
  printf 'quint-check.sh: %s\n' "$*" >&2
  exit 2
}
usage() {
  refuse "usage: quint-check.sh <typecheck|test|hold|violate|tlc|verify> <argument>... [<option>]... (the script's header" \
    "gives each kind's arguments and options)"
}
# A command as a shell would read it back, each word quoted where it needs to be.
shown() {
  local line
  printf -v line '%q ' "$@"
  printf '%s' "${line% }"
}

[[ $# -ge 1 ]] || usage
kind=$1
shift
case $kind in
  typecheck) takes=(--main --timeout) ;;
  test) takes=(--main --seed --samples --timeout) ;;
  hold) takes=(--main --init --step --seed --samples --steps --timeout --allow-violation) ;;
  violate) takes=(--main --init --step --seed --samples --steps --tlc-fallback --heap --workers --timeout --transpile-timeout) ;;
  tlc) takes=(--main --init --step --heap --workers --temporal --timeout --transpile-timeout --allow-violation) ;;
  verify) takes=(--main --init --step --steps --heap --timeout --allow-violation) ;;
  *) refuse "the kind is typecheck, test, hold, violate, tlc or verify, got '$kind'" ;;
esac

seed='' samples='' steps='' heap='' workers='' fallback='' temporal=''
main='' init=init step=step timeout=0 transpile_timeout=1800 allow=''
args=()
while [[ $# -gt 0 ]]; do
  option=$1
  case $option in
    --seed | --samples | --steps | --heap | --workers | --main | --init | --step | --timeout | --transpile-timeout | --allow-violation)
      [[ $# -ge 2 ]] || refuse "$option takes a value"
      value=$2
      shift 2
      ;;
    --tlc-fallback | --temporal) shift ;;
    --*) refuse "no kind takes the option '$option'" ;;
    *)
      args+=("$option")
      shift
      continue
      ;;
  esac
  [[ " ${takes[*]-} " == *" $option "* ]] || refuse "$kind takes no $option"
  case $option in
    --seed)
      [[ $value =~ ^(0x[0-9a-fA-F]+|[0-9]+)$ ]] ||
        refuse "--seed takes a number, decimal or 0x hexadecimal, got '$value'"
      seed=$value
      ;;
    --samples)
      [[ $value =~ ^[1-9][0-9]*$ ]] || refuse "--samples takes a count of at least 1, got '$value'"
      samples=$value
      ;;
    --steps)
      [[ $value =~ ^[1-9][0-9]*$ || ($value == 0 && $kind == verify) ]] ||
        refuse "--steps takes a positive count, or zero for verify, got '$value'"
      steps=$value
      ;;
    --heap)
      [[ $value =~ ^[1-9][0-9]*[mMgG]$ ]] || refuse "--heap takes a size such as 12G, got '$value'"
      heap=$value
      ;;
    --workers)
      [[ $value =~ ^[1-9][0-9]*$ ]] || refuse "--workers takes a count of at least 1, got '$value'"
      workers=$value
      ;;
    --main | --init | --step)
      [[ $value =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || refuse "$option takes a Quint identifier"
      case $option in --main) main=$value ;; --init) init=$value ;; --step) step=$value ;; esac
      ;;
    --timeout | --transpile-timeout)
      [[ $value =~ ^[1-9][0-9]*$ ]] || refuse "$option takes positive seconds"
      if [[ $option == --timeout ]]; then timeout=$value; else transpile_timeout=$value; fi
      ;;
    --allow-violation)
      [[ -n ${value//[[:space:]]/} ]] || refuse "--allow-violation needs its declared reason"
      allow=$value
      ;;
    --tlc-fallback) fallback=1 ;;
    --temporal) temporal=1 ;;
  esac
done

name='[A-Za-z_][A-Za-z0-9_]*'
case $kind in
  typecheck | test)
    [[ ${#args[@]} == 1 ]] || refuse "$kind takes one argument, the module, got ${#args[@]}"
    file=${args[0]}
    ;;
  hold)
    [[ ${#args[@]} -ge 2 ]] || refuse "hold takes the module and at least one property"
    file=${args[0]}
    properties=("${args[@]:1}")
    for property in "${properties[@]}"; do
      [[ $property =~ ^$name(::$name)*$ ]] ||
        refuse "'$property' is no property's name: hold checks definitions by name"
    done
    ;;
  violate)
    [[ ${#args[@]} == 2 ]] || refuse "violate takes the module and one property, got ${#args[@]} arguments"
    file=${args[0]}
    property=${args[1]}
    [[ -n $property ]] || refuse "violate's property is empty"
    [[ -n $fallback || -z $heap$workers ]] ||
      refuse "--heap and --workers bound TLC, which violate runs only with --tlc-fallback"
    ;;
  verify)
    [[ ${#args[@]} == 3 ]] || refuse "verify takes hold or violation, the module and one property"
    expected=${args[0]} file=${args[1]} property=${args[2]}
    [[ $expected == hold || $expected == violation ]] || refuse "verify expects hold or violation"
    [[ $property =~ ^$name$ ]] || refuse "verify needs one property's name"
    [[ -n $steps && -n $heap && $timeout != 0 ]] || refuse "verify needs --steps, --heap and --timeout"
    ;;
  tlc)
    [[ ${#args[@]} -ge 4 ]] ||
      refuse "tlc takes hold or violation, the module, the trace file and at least one property"
    expected=${args[0]}
    file=${args[1]}
    trace=${args[2]}
    properties=("${args[@]:3}")
    case $expected in
      hold | violation) ;;
      *) refuse "the expected result is hold or violation, got '$expected'" ;;
    esac
    for property in "${properties[@]}"; do
      [[ $property =~ ^$name$ || ($expected == violation && $property =~ ^not\($name\)$) ]] ||
        refuse "'$property' is no property's name or negated witness"
    done
    # A violate property runs alone, so that its break is its own.
    [[ $expected == hold || ${#properties[@]} == 1 ]] || refuse "a run that must break names one property"
    ;;
esac
case $kind in
  test) [[ -n $samples ]] || refuse "test takes --samples: with --seed, Quint's --max-samples defaults to 1" ;;
  hold | violate)
    [[ -n $samples && -n $steps ]] ||
      refuse "$kind takes --samples and --steps, its bounds, which the model's job and README give"
    ;;
esac

[[ $file == *.qnt && -f $file ]] || refuse "no Quint module at '$file'"
model=$(basename -- "$file" .qnt)
selected_main=$main
main=${main:-$model}
[[ ($kind != tlc && -z $fallback) || $model =~ ^$name$ ]] ||
  refuse "'$file' names no Quint module, which TLC's transpile needs: its name is the module's"
quint=${QUINT:-quint}
command -v -- "$quint" >/dev/null 2>&1 ||
  refuse "no Quint at '$quint': set QUINT, or put quint on PATH, as tests/models/README.md (\"Run a model\") says"
for dependency in jq python3; do
  command -v "$dependency" >/dev/null 2>&1 || refuse "no $dependency on PATH, which reads native checker results"
done

# The settings TLC needs, checked where a run of TLC starts; sets java and jar, and TLC's bounds.
need_tlc() {
  local missing=() setting
  for setting in QUINT_HOME JAVA_HOME APALACHE_VERSION; do
    [[ -n ${!setting-} ]] || missing+=("$setting")
  done
  if [[ ${#missing[@]} -gt 0 ]]; then
    refuse "TLC runs Java, only in CI or in a build Job, and the environment lacks ${missing[*]}: export" \
      "what '.github/actions/install-model-tools/install.sh --java <tools dir>' prints" \
      "(tests/models/README.md, \"Run a model\")"
  fi
  java=$JAVA_HOME/bin/java
  jar=$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/lib/apalache.jar
  [[ -x $java ]] || refuse "no Java at $java"
  [[ -f $jar ]] || refuse "no Apalache jar at $jar"
  PATH=$JAVA_HOME/bin:$PATH
  heap=${heap:-12G}
  workers=${workers:-4}
}

commit=$(git rev-parse HEAD 2>/dev/null) || commit=
say "$kind of model $model ($file) at ${commit:-no git commit}"
if [[ -n $commit ]] && ! git diff --quiet HEAD -- "$(dirname -- "$file")/*.qnt" 2>/dev/null; then
  say "the Quint files of the model's directory differ from that commit (git diff HEAD), as a planted fault makes them"
fi

temp=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
work=$(mktemp -d "$temp/quint-check.XXXXXX")
MODEL_SOURCE_KEY=$(python3 "$script_dir/model-results.py" compile-key "$file" "$main" "$init" "$step" \
  "${properties[*]-${property-}}" "$kind" "$samples" "$steps" "$seed" "$temporal" "${expected-}")
export MODEL_SOURCE_KEY
if [[ -n ${MODEL_BASELINES-} ]]; then
  python3 "$script_dir/model-results.py" require-env || { result_kind=baseline; exit 1; }
fi

# The seed of a simulator run or of the tests, drawn where --seed gives none, printed and handed on.
choose_seed() {
  if [[ -z $seed ]]; then
    seed=$(python3 "$script_dir/model-results.py" seed)
    say "seed $seed, drawn for this run: pass --seed $seed to replay it"
  else
    say "seed $seed"
  fi
  if [[ -n ${GITHUB_OUTPUT-} ]]; then printf 'seed=%s\n' "$seed" >>"$GITHUB_OUTPUT"; fi
}

# Sets label to a property as part of a file's name: each run of its characters other than letters, digits and _
# made one -, trimmed, or `property` where nothing is left.
label_of() {
  label=$(printf '%s' "$1" | tr -cs 'A-Za-z0-9_' '-')
  label=${label#-}
  label=${label%-}
  label=${label:-property}
}

# Runs one owned process group through the shared deadline and continuation accounting.
capture() {
  code=0
  python3 "$script_dir/model-process.py" --timeout "${command_timeout:-$timeout}" --result "$work/process.json" \
    "${saved[@]}" -- "$@" || code=$?
  result_kind=$(jq -r '.reason // "infrastructure"' "$work/process.json")
}
saved=()
run() {
  say "run: $(shown "$@")"
  local started=$SECONDS
  capture "$@"
  say "$(basename -- "$1") ${2-} ended in $((SECONDS - started)) s with exit status $code"
}

# Sets status to the `status` of a Quint --out file, or to nothing where it holds none.
read_status() {
  say "read: jq -r '.status // empty' $(shown "$1")"
  status=$(jq -r '.status // empty' "$1" 2>/dev/null) || status=
  [[ -n $status ]] || result_kind=missing_result
}

# Prints Quint's message and errors from an --out file.
explain() {
  if [[ ! -s $1 ]]; then
    say "Quint wrote no output to $1"
    return
  fi
  jq -r '(.message // empty | "Quint: \(.)"), (.errors[]? | "Quint error: \(.explanation // tojson)")' "$1" || true
}

# On a violation: keeps the run's trace at the path itf names, and prints each of its states.
keep_trace() {
  if [[ ! -s $work/run.itf.json ]]; then
    say "Quint wrote no trace to $work/run.itf.json"
    return
  fi
  mv -f -- "$work/run.itf.json" "$itf"
  say "the trace, $(jq '.states | length' "$itf") states in the Informal Trace Format:"
  jq -c '.states[]' "$itf"
  say "trace: $itf"
}

# One simulator run of the module with the invariant options given; sets status.
simulate() {
  mkdir -p -- "$temp/traces"
  rm -f -- "$itf" # A trace there is from an earlier run.
  if [[ -n ${GITHUB_OUTPUT-} ]]; then printf 'itf=%s\n' "$itf" >>"$GITHUB_OUTPUT"; fi
  saved=(--save "$work/run.json" --save "$work/run.itf.json")
  MODEL_PHASE=simulate run "$quint" run --backend=rust --main="$main" --init="$init" --step="$step" --seed="$seed" \
    --max-samples="$samples" --max-steps="$steps" --n-threads=1 "$@" \
    --out "$work/run.json" --out-itf "$work/run.itf.json" "$file"
  saved=()
  [[ $result_kind == completed ]] || { status=; return; }
  read_status "$work/run.json"
}

# One TLC run, which the tlc kind and violate's --tlc-fallback share, with the arguments <expected> <trace>
# <invariant> <keyword> <name>...: transpiles the module with that --invariant, writes a .cfg with one line of the
# keyword (INVARIANT or PROPERTY) for each name, keeps a violation's trace at the trace file, and passes only on the
# one exit status that expected (hold or violation) and the keyword name: 0 for hold, 12 for the violation of an
# invariant, 13 for that of a temporal property.
check_tlc() {
  local expected=$1 trace=$2 invariant=$3 keyword=$4 entry pass=0
  shift 4
  if [[ $expected == violation && $keyword == INVARIANT ]]; then pass=12; fi
  if [[ $expected == violation && $keyword == PROPERTY ]]; then pass=13; fi
  trace=$(realpath -m -- "$trace")
  mkdir -p -- "$(dirname -- "$trace")"
  rm -f -- "$trace" # A trace file there is from an earlier run.
  say "TLC: expected $expected, which passes only on TLC's exit $pass; $keyword $*; $workers workers, a heap" \
    "of $heap; its trace file $trace"

  # The TLA+ is Quint's standard output, which begins with its `---- MODULE` line; anything else there is
  # Quint's notice of a failure or of a tool it tried to fetch.
  local compile=("$quint" compile --target=tlaplus --main "$main" --init "$init" --step "$step" --invariant "$invariant"
    --apalache-version "$APALACHE_VERSION" --verbosity=0 "$file")
  local cache
  cache=$(python3 "$script_dir/model-results.py" compile-key "$file" "$main" "$init" "$step" "$invariant")
  say "transpile: $(shown "${compile[@]}")"
  local started=$SECONDS
  MODEL_APALACHE_WORK=$work/backend MODEL_CACHE_KEY=$cache MODEL_PHASE=transpile command_timeout=$transpile_timeout capture \
    python3 "$script_dir/model-results.py" server "$heap" "${compile[@]}" >"$work/$main.tla"
  if [[ $code != 0 ]]; then
    cat -- "$work/$main.tla"
    say "quint compile failed after $((SECONDS - started)) s; expected $expected: fail"
    exit 1
  fi
  if [[ $(head -c 4 -- "$work/$main.tla") != ---- ]]; then
    cat -- "$work/$main.tla"
    say "quint compile wrote no TLA+ module after $((SECONDS - started)) s; expected $expected: fail"
    exit 1
  fi
  say "transpiled in $((SECONDS - started)) s"

  # A TLA+ module name may begin with a digit and a Quint module name may not, so the wrapper's name is no
  # module's.
  local wrapper=1_run
  printf -- '---- MODULE %s ----\nEXTENDS %s\n====\n' "$wrapper" "$main" >"$work/$wrapper.tla"
  {
    printf 'INIT q_init\nNEXT q_step\n'
    for entry in "$@"; do
      if [[ $entry == not\(*\) ]]; then
        printf 'INVARIANT q_inv\n'
      else
        printf '%s %s\n' "$keyword" "$entry"
      fi
    done
  } >"$work/$wrapper.cfg"
  mkdir -- "$work/meta"

  local tlc=("$java" "-Xmx$heap" -Xss515m -cp "$jar" tlc2.TLC -deadlock -workers "$workers" -dumpTrace json "$trace")
  say "run: $(shown "${tlc[@]}")"
  started=$SECONDS
  local status
  code=0
  MODEL_PHASE=tlc python3 "$script_dir/model-process.py" --timeout "$timeout" --result "$work/process.json" \
    --save "$trace" --tlc-meta "$work/meta" --tlc-main "$work/$wrapper.tla" -- "${tlc[@]}" \
    >"$work/tlc.out" 2>&1 || code=$?
  cat -- "$work/tlc.out"
  status=$code
  result_kind=$(jq -r '.reason // "infrastructure"' "$work/process.json")
  [[ $result_kind == completed ]] || { say "TLC decided nothing: $result_kind"; exit 1; }
  if [[ $status == 0 ]] && { ! grep -Eq '^Model checking completed\. No error has been found\.' "$work/tlc.out" ||
    ! grep -Eq '[1-9][0-9,]* distinct states found, 0 states left on queue' "$work/tlc.out"; }; then
    result_kind=incomplete_output
    exit 1
  fi
  if [[ $status == 12 && $keyword == PROPERTY && $# == 1 ]]; then pass=12; fi
  if [[ ($status == 12 && $keyword == INVARIANT) || ($status == 13 && $keyword == PROPERTY) || ($status == 12 && $keyword == PROPERTY && $# == 1) ]]; then
    : # The wrapper checks only the named invariant or temporal property.
  elif [[ $status != 0 ]]; then
    result_kind=infrastructure
    exit 1
  fi
  local seconds=$((SECONDS - started)) states broken result

  states=$(grep -oE '[0-9,]+ distinct states found' -- "$work/tlc.out" | tail -n 1 | cut -d ' ' -f 1) || states=
  broken=$(sed -n 's/^Error: Invariant \([^ ]*\) is violated.*/\1/p;T;q' -- "$work/tlc.out")
  case $status in
    0) result="no violation" ;;
    12) result="an invariant broken (VIOLATION_SAFETY)" ;;
    13)
      result="a temporal property broken (VIOLATION_LIVENESS)"
      # TLC's message of a liveness break names no property, so a run of one names it here.
      if [[ $# == 1 && $keyword == PROPERTY ]]; then broken=$1; fi
      ;;
    *) result="no result" ;;
  esac
  say "TLC ended in $seconds s with exit status $status: $result; ${states:-no count of} distinct states"
  if [[ $status == 12 || $status == 13 ]]; then
    say "broken: ${broken:-a property that the output does not name}"
    if [[ -f $trace ]]; then
      say "trace: $trace (TLC's error trace is in its output above)"
    else
      say "TLC wrote no trace file at $trace (its error trace is in its output above)"
    fi
  fi
  if [[ $status == 0 || $status == 12 || $status == 13 ]]; then
    decide fail property
    if [[ -n $allow ]]; then
      observation=not_observed
      [[ $status == 0 ]] || observation=observed
      decide pass property
      say "co-violation $observation: $allow"
      return
    fi
  fi
  if [[ $status != "$pass" ]]; then
    say "expected $expected, and TLC's exit status $status is not $pass: fail"
    exit 1
  fi
  say "expected $expected, TLC's exit status $pass: pass"
  decide pass property
}

case $kind in
  typecheck)
    selector=()
    [[ -z $selected_main ]] || selector=(--main "$selected_main")
    MODEL_PHASE=typecheck run "$quint" typecheck "${selector[@]}" "$file"
    [[ $code == 0 && $result_kind == completed ]] || { say "quint typecheck: fail"; exit 1; }
    decide pass typecheck
    say "quint typecheck: pass"
    ;;

  test)
    choose_seed
    MODEL_PHASE=test run "$quint" test --backend=rust --main="$main" --seed="$seed" --max-samples="$samples" "$file"
    if [[ $result_kind == completed && $code == 0 ]]; then
      decide pass property
    elif [[ $result_kind == completed ]] && grep -q 'QNT508' "$work/process.stdout" "$work/process.stderr"; then
      decide fail property
    elif [[ $result_kind == completed ]]; then
      result_kind=infrastructure
    fi
    [[ $verdict == pass ]] || { say "quint test: fail"; exit 1; }
    say "quint test: pass"
    ;;

  hold)
    say "hold: ${properties[*]}, together, in $samples samples of $steps steps on one thread"
    choose_seed
    # One run of several properties does not say which broke, so only a run of one names its property.
    if [[ ${#properties[@]} == 1 ]]; then
      label_of "${properties[0]}"
      itf=$temp/traces/$model-hold-$label-$seed.itf.json
    else
      itf=$temp/traces/$model-hold-$seed.itf.json
    fi
    simulate --invariants "${properties[@]}"
    case $status in
      ok)
        [[ $code == 0 ]] || { result_kind=infrastructure; exit 1; }
        decide pass sample
        [[ -z $allow ]] || { observation=not_observed; say "co-violation not observed: $allow"; }
        say "status ok, expected ok: pass"
        ;;
      violation)
        [[ $code != 0 && -s $work/run.itf.json ]] || { result_kind=incomplete_output; exit 1; }
        keep_trace
        decide fail property
        if [[ -n $allow ]]; then
          observation=observed
          decide pass sample
          say "co-violation observed: $allow"
        fi
        broken=${properties[*]}
        [[ ${#properties[@]} == 1 ]] || broken="at least one of $broken"
        say "status violation: the trace's last state breaks $broken; expected ok: fail"
        [[ $verdict == pass ]] || exit 1
        ;;
      *)
        explain "$work/run.json"
        say "status ${status:-none} in Quint's --out, expected ok: fail"
        exit 1
        ;;
    esac
    ;;

  violate)
    then_tlc=${fallback:+, then in TLC where they give no verdict}
    say "violate: $property, in $samples samples of $steps steps on one thread$then_tlc"
    choose_seed
    label_of "$property"
    itf=$temp/traces/$model-violate-$label-$seed.itf.json
    simulate --invariant="$property"
    case $status in
      violation)
        [[ $code != 0 && -s $work/run.itf.json ]] || { result_kind=incomplete_output; exit 1; }
        keep_trace
        decide pass property
        say "status violation, expected violation: pass"
        exit 0
        ;;
      ok) ;;
      *)
        explain "$work/run.json"
        say "status ${status:-none} in Quint's --out, expected violation: fail"
        exit 1
        ;;
    esac
    say "status ok: the simulator gave no verdict, since none of its $samples samples of $steps steps broke" \
      "$property, and a search that finds no trace shows nothing about whether one exists"
    if [[ -z $fallback ]]; then
      say "expected violation, and with no --tlc-fallback nothing else decides: fail"
      result_kind=no_counterexample
      exit 1
    fi
    say "so TLC decides (--tlc-fallback): the transpile writes $property as q_inv, the one INVARIANT TLC checks"
    need_tlc
    check_tlc violation "$temp/traces/$model-violate-$label-tlc.json" "$property" INVARIANT q_inv
    ;;

  verify)
    need_tlc
    code=0
    MODEL_PHASE=verify MODEL_VERIFY_RESULT="$work/verify.json" python3 "$script_dir/model-results.py" verify \
      "$file" "$main" "$init" "$step" "$property" "$steps" "$heap" "$timeout" "$expected" "$allow" || code=$?
    if [[ -f $work/verify.json ]]; then
      verdict=$(jq -r '.verdict' "$work/verify.json")
      result_kind=$(jq -r '.result_kind' "$work/verify.json")
      observation=$(jq -r '.observation // ""' "$work/verify.json")
    else
      result_kind=infrastructure
    fi
    exit "$code"
    ;;

  tlc)
    need_tlc
    # A temporal property is checked alone, with no INVARIANT line, so that no broken invariant stands for it.
    if [[ -n $temporal ]]; then
      check_tlc "$expected" "$trace" true PROPERTY "${properties[@]}"
    else
      if [[ ${#properties[@]} == 1 && ${properties[0]} == not\(*\) ]]; then
        check_tlc "$expected" "$trace" "${properties[0]}" INVARIANT "${properties[@]}"
      else
        check_tlc "$expected" "$trace" true INVARIANT "${properties[@]}"
      fi
    fi
    ;;
esac
