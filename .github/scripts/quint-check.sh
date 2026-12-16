#!/usr/bin/env bash
# .github/scripts/quint-check.sh <kind> <argument>... [<option>]...
#
# One check of a Quint model, as one Bazel test target of the model runs it: every Quint model's check
# targets call this script, one call and one check per target, and the model's README gives the same call for a
# person. Run it from the model's directory, as the targets do, or name the module by its path. After the kind, a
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
#       Passes only where the `status` of --out is `violation` and --out-itf holds a violation's trace: at least
#       one state, with the `#meta` status `violation`. Where the module's init admits no state, Quint reports
#       `violation` with no trace, and nothing was reached: that fails the check, with no TLC run, since TLC would
#       check the same init. Where a later sample's init gives no state, which ends the run, Quint reports
#       `violation` with an earlier sample's trace, of the status `ok`. That and `ok` are no verdict: a sampled
#       search that finds no trace shows nothing about whether one exists. Without --tlc-fallback no verdict fails
#       the check. With it, TLC decides, through the same TLC run as the tlc kind (below) on the module transpiled
#       with --invariant=<property>, which passes only on TLC's exit 12 and keeps TLC's trace of the violation at
#       <trace directory>/<model>-violate-<property>-tlc.json.
#   tlc <hold|violation> [--temporal] <module.qnt> <trace file> <property>... [--heap <size>] [--workers <n>]
#       TLC's own command on the module Quint transpiles (below), for bounds the simulator cannot reach, keeping
#       TLC's trace of a violation at <trace file>, which a relative path names in the trace directory (below).
#       `violation` names exactly one property. Each property is an invariant, or with --temporal a temporal
#       property, which TLC then checks apart from every invariant.
#   compile <module.qnt> <out.tla>
#       The transpile of a TLC run (below) alone, with --invariant true, and no TLC: writes the module's TLA+ to
#       <out.tla>, whose file name must be the module's, <module>.tla, since TLC finds a module by its file's name,
#       and its SHA-256 to <out.tla>.sha256 in sha256sum's form, and prints the SHA-256. Where GITHUB_OUTPUT is set,
#       it writes `sha256=<SHA-256>` to it. Passes only where the transpile exits 0 and writes a TLA+ module. The deep
#       parts compile tests/models/plan-workflow/family_data.qnt so, once, for the tlc-data runs that read it.
#   tlc-data <hold|violation> [--temporal] <compiled.tla> <SHA-256> <data.tla> <constant>=<definition>...
#            <trace file> <property>... [--heap <size>] [--workers <n>]
#       The TLC run of the tlc kind on a module that the compile kind wrote, with each constant <constant> bound to
#       the definition <definition> of the TLA+ module <data.tla>, and with no Quint check, no transpile and no
#       Apalache server. The argument after <data.tla> is the first binding, and each argument after it that holds
#       = is one more, each binding a constant of the compiled module to a definition of that one data module; the
#       first argument that holds no = is <trace file>. It refuses a <compiled.tla> that is missing or whose SHA-256
#       is not <SHA-256>, before it reads anything else, a <data.tla> that is missing, and a binding that is not two
#       names joined by =. Each property is a definition of the compiled module. `violation` without --temporal may
#       name several invariants, each its own INVARIANT line, and then passes only where TLC names one of them
#       broken (below); with --temporal it names one property, as the tlc kind's does. The expected result, the
#       exit status that passes, the distinct state a hold needs and the trace file are the tlc kind's, so a module
#       compiled once checks the plans of each part as that part's own compile would.
#
# Quint exits 1 for a violation and for an error alike, so hold and violate read Quint's verdict from the `status`
# of its --out JSON with jq, and violate a `violation` from its trace too. Any other status fails the check, and so
# does none, which is what a load or typecheck error writes; the script names the status it read, and prints
# Quint's message and errors. Quint's --out does not say which of several properties broke: the last state of the
# trace is one where at least one does not hold.
#
# Simulator runs take one thread, so a seed alone replays a run. Where --seed is not given, the script draws a new
# 64-bit seed from /dev/urandom, prints it and passes it, since Quint 0.35.0 prints a run's seed only where the run
# finds a violation. With --seed, Quint's --max-samples defaults to 1, so --samples is required, and --steps with
# it for a run. To replay a run, pass the seed its log prints as --seed.
#
# On a violation, hold and violate print each state of the run's trace (--out-itf, in the Informal Trace Format)
# and keep it in the trace directory as <model>-hold-<property>-<seed>.itf.json where hold is given one property,
# as <model>-hold-<seed>.itf.json where it is given several, since one run of several does not say which broke,
# or as <model>-violate-<property>-<seed>.itf.json, each run of the property's characters other than letters,
# digits and _ made one -, and print that path; a run that breaks nothing leaves no file there. The trace
# directory is $TEST_UNDECLARED_OUTPUTS_DIR under Bazel, which keeps a failed test's traces among its outputs,
# and else $RUNNER_TEMP/traces, $TMPDIR/traces or /tmp/traces. Where GITHUB_OUTPUT is set, test, hold and violate
# write `seed=<seed>` to it, and hold and violate `itf=<that path>`.
#
# A TLC run transpiles the main module once, `quint compile --target=tlaplus --main <module> --invariant
# <invariant> --server-endpoint localhost:<port>`, which calls the Apalache command that `quint verify
# --backend=tlc` calls and writes the same TLA+, through an Apalache server the script starts for that transpile
# alone, on a free port of localhost, and stops after it: two checks that run at once share no server, so one's
# end stops no transpile of the other's. The module's name is its file's name, as Quint's default `--main` takes
# it. The tlc kind passes `--invariant true`, which leaves Quint's own `q_inv` out, and each property it checks is
# a definition of the module by its own name; violate's fallback passes its property, which Quint writes as
# `q_inv`. The transpile, the compile kind's too, runs $QUINT_TLC_COMPILE where it is set: the patched compile
# that .github/actions/install-model-tools/install.sh installs with --patched-compile, since stock Quint 0.35.0
# cannot compile a model as large as plan-workflow's (that install.sh says why). Every other Quint command of
# every kind runs Quint. The script writes a wrapper module that extends the transpiled one, or for tlc-data the
# compiled module and the data module, and the wrapper's .cfg beside it: `INIT q_init`, `NEXT q_step`, and one
# `INVARIANT` line for each property of the tlc kind, so that TLC's message names the property that broke, or with
# --temporal one `PROPERTY` line for each and no `INVARIANT` line, so that a broken invariant cannot stand for a
# temporal property's break, or the one line `INVARIANT q_inv` for the fallback, and for tlc-data one line
# `CONSTANT <constant> <- <definition>` for each binding after them. Then it runs TLC from Apalache's jar:
#   java -Xmx<heap> -Xss515m -cp <apalache.jar> tlc2.TLC -deadlock -workers <n> -metadir <dir> \
#     -dumpTrace json <trace file> <wrapper>
# and prints TLC's own output, the count of distinct states and the time. TLC's exit statuses are those of
# tlc2.output.EC.ExitStatus (https://github.com/tlaplus/tlaplus, tlatools/org.lamport.tlatools/src/tlc2/output/EC.java).
# Each run passes on one status: `hold` on SUCCESS 0, the model checked to the end with no property broken, and
# then only where TLC's output counts at least one distinct state, since TLC exits 0 too where the module's init
# admits no state, and a hold over no state checks nothing; `violation`, and the fallback, on VIOLATION_SAFETY 12
# alone, an invariant broken; and `violation --temporal` on VIOLATION_LIVENESS 13 alone, a temporal property
# broken. A tlc-data `violation` of several invariants passes on 12 only where TLC's line `Error: Invariant <name>
# is violated` names one of them, since the status does not say which invariant broke, and fails where that line
# names another or there is none. Any other status fails the run, and the script names it, 13 for an invariant's
# run and 12 for a temporal property's among them: 10, 11 and 14 are another kind of violation (an assumption, a
# deadlock, which -deadlock turns off, an assertion), 75 to 77 a failed evaluation, 150 to 153 and 255 an error,
# and a run that a signal or a deadline ended has a status of its own too. So the script runs TLC itself rather
# than through `quint verify --backend=tlc`, whose --out reads `violation` for each of 10 to 14.
# On a violation, TLC prints the trace in its output, which passes through to the log, and writes it as JSON to
# the trace file (TLC's -dumpTrace json), which stays at that path; the script names that path. A run that breaks
# nothing leaves no trace file. The trace file's path is made absolute, since TLC writes it relative to the
# directory Java runs in.
#
# TLC needs Java and Apalache: JAVA_HOME, a Java runtime, and APALACHE_HOME, Apalache's distribution, whose
# lib/apalache.jar holds TLC and whose bin/apalache-mc starts the server. A model's Bazel targets get both from
# the tlc tool of bazel/tools/defs.bzl, the rows of .github/ci-tools.yaml that Bazel fetches; a person gets them
# from what `.github/actions/install-model-tools/install.sh --java <tools dir>` prints, where APALACHE_HOME
# defaults to $QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache. The tlc, tlc-data and compile kinds, and
# violate's --tlc-fallback where the simulator gives no verdict, refuse to run without them. Each puts
# $JAVA_HOME/bin first on PATH, since apalache-mc runs the `java` that PATH finds; tlc-data transpiles nothing and
# starts no server. TLC's bounds are a heap of 12G and 4 workers, for GitHub's runner of 4 CPUs and 16 GB, unless
# --heap and --workers say otherwise.
#
# Quint is $QUINT where it is set, else the quint on PATH, as Bazel's quint tool and install.sh give it; tlc-data
# runs no Quint and needs none. The script prints each Quint and TLC command it runs before it runs it, then the jq
# read of Quint's verdict, and the verdict.
# Exit 0: the check passed. Exit 1: it failed, or a tool failed. Exit 2: the arguments or the environment, each
# refusal naming its cause.
set -euo pipefail

say() { printf 'quint-check.sh: %s\n' "$*"; }
refuse() {
  printf 'quint-check.sh: %s\n' "$*" >&2
  exit 2
}
usage() {
  refuse "usage: quint-check.sh <typecheck|test|hold|violate|tlc|compile|tlc-data> <argument>... [<option>]... (the" \
    "script's header gives each kind's arguments and options)"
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
  typecheck) takes=() ;;
  test) takes=(--seed --samples) ;;
  hold) takes=(--seed --samples --steps) ;;
  violate) takes=(--seed --samples --steps --tlc-fallback --heap --workers) ;;
  tlc | tlc-data) takes=(--heap --workers --temporal) ;;
  compile) takes=() ;;
  *) refuse "the kind is typecheck, test, hold, violate, tlc, compile or tlc-data, got '$kind'" ;;
esac

seed='' samples='' steps='' heap='' workers='' fallback='' temporal=''
args=()
while [[ $# -gt 0 ]]; do
  option=$1
  case $option in
    --seed | --samples | --steps | --heap | --workers)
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
      [[ $value =~ ^[1-9][0-9]*$ ]] || refuse "--steps takes a count of at least 1, got '$value'"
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
  tlc | tlc-data)
    if [[ $kind == tlc ]]; then
      [[ ${#args[@]} -ge 4 ]] ||
        refuse "tlc takes hold or violation, the module, the trace file and at least one property"
      file=${args[1]}
      trace=${args[2]}
      properties=("${args[@]:3}")
    else
      # The argument after the data module is a binding, and so is each after it that holds =; the next is the
      # trace file.
      next=5
      while [[ $next -lt ${#args[@]} ]] && [[ ${args[next]} == *=* ]]; do next=$((next + 1)); done
      [[ ${#args[@]} -ge $((next + 2)) ]] ||
        refuse "tlc-data takes hold or violation, the compiled module, its SHA-256, the data module," \
          "one or more <constant>=<definition>, the trace file and at least one property"
      file=${args[1]}
      sha256=${args[2]}
      data=${args[3]}
      bindings=("${args[@]:4:next-4}")
      trace=${args[next]}
      properties=("${args[@]:next+1}")
    fi
    expected=${args[0]}
    case $expected in
      hold | violation) ;;
      *) refuse "the expected result is hold or violation, got '$expected'" ;;
    esac
    for property in "${properties[@]}"; do
      [[ $property =~ ^$name$ ]] || refuse "'$property' is no property's name"
    done
    # A violate property runs alone, so that its break is its own. tlc-data's run of invariants alone may name
    # several that must break, and passes only where TLC names one of them broken (check_tlc).
    [[ $expected == hold || ${#properties[@]} == 1 || ($kind == tlc-data && -z $temporal) ]] ||
      refuse "a run that must break names one property"
    ;;
  compile)
    [[ ${#args[@]} == 2 ]] || refuse "compile takes the module and the TLA+ file it writes, got ${#args[@]} arguments"
    file=${args[0]}
    out=${args[1]}
    ;;
esac
case $kind in
  test) [[ -n $samples ]] || refuse "test takes --samples: with --seed, Quint's --max-samples defaults to 1" ;;
  hold | violate)
    [[ -n $samples && -n $steps ]] ||
      refuse "$kind takes --samples and --steps, its bounds, which the model's targets and README give"
    ;;
esac

if [[ $kind == tlc-data ]]; then
  # The compiled module is checked before anything else is read, so that a part whose run compiled no module, or
  # another one, runs no TLC.
  [[ $file == *.tla && -f $file ]] ||
    refuse "no compiled module at '$file': tlc-data checks the module that the compile kind wrote in this run"
  [[ $sha256 =~ ^[0-9a-f]{64}$ ]] || refuse "a SHA-256 is 64 lower-case hexadecimal characters, got '$sha256'"
  actual=$(sha256sum -- "$file" | cut -d ' ' -f 1)
  [[ $actual == "$sha256" ]] ||
    refuse "the compiled module $file has the SHA-256 $actual, not $sha256: it is not the module that was compiled"
  model=$(basename -- "$file" .tla)
  [[ $model =~ ^$name$ ]] || refuse "'$file' names no TLA+ module: TLC finds a module by its file's name"
  [[ $data == *.tla && -f $data ]] || refuse "no data module at '$data'"
  data_module=$(basename -- "$data" .tla)
  [[ $data_module =~ ^$name$ && $data_module != "$model" ]] ||
    refuse "'$data' names no TLA+ module but the compiled one: TLC finds a module by its file's name"
  bound=
  for binding in "${bindings[@]}"; do
    [[ $binding =~ ^$name=$name$ ]] || refuse "the binding is <constant>=<definition>, got '$binding'"
    bound+="${bound:+; }CONSTANT ${binding%%=*} <- ${binding#*=}"
  done
else
  [[ $file == *.qnt && -f $file ]] || refuse "no Quint module at '$file'"
  model=$(basename -- "$file" .qnt)
  [[ ($kind != tlc && $kind != compile && -z $fallback) || $model =~ ^$name$ ]] ||
    refuse "'$file' names no Quint module, which TLC's transpile needs: its name is the module's"
  quint=${QUINT:-quint}
  command -v -- "$quint" >/dev/null 2>&1 ||
    refuse "no Quint at '$quint': set QUINT, or put quint on PATH, as tests/models/README.md (\"Run a model\") says"
fi
if [[ $kind == hold || $kind == violate ]]; then
  command -v jq >/dev/null 2>&1 || refuse "no jq on PATH, which reads Quint's verdict"
fi
if [[ $kind == compile && $(basename -- "$out") != "$model.tla" ]]; then
  refuse "compile writes the module $model to a file named $model.tla, since TLC finds a module by its file's" \
    "name, got '$out'"
fi

# The settings TLC needs, checked where a run of TLC starts; sets java, jar and server, and TLC's bounds.
need_tlc() {
  local apalache=${APALACHE_HOME-} missing=()
  if [[ -z $apalache && -n ${QUINT_HOME-} && -n ${APALACHE_VERSION-} ]]; then
    apalache=$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache
  fi
  [[ -n ${JAVA_HOME-} ]] || missing+=(JAVA_HOME)
  [[ -n $apalache ]] || missing+=("APALACHE_HOME (or QUINT_HOME and APALACHE_VERSION)")
  if [[ ${#missing[@]} -gt 0 ]]; then
    refuse "TLC needs Java and Apalache, and the environment lacks ${missing[*]}: run the check as its Bazel" \
      "target, whose tlc tool gives both, or export what '.github/actions/install-model-tools/install.sh --java" \
      "<tools dir>' prints (tests/models/README.md, \"Run a model\")"
  fi
  java=$JAVA_HOME/bin/java
  jar=$apalache/lib/apalache.jar
  server=$apalache/bin/apalache-mc
  [[ -x $java ]] || refuse "no Java at $java"
  [[ -f $jar ]] || refuse "no Apalache jar at $jar"
  [[ -x $server ]] || refuse "no Apalache server at $server"
  PATH=$JAVA_HOME/bin:$PATH
  heap=${heap:-12G}
  workers=${workers:-4}
}

commit=$(git rev-parse HEAD 2>/dev/null) || commit=
if [[ $kind == tlc-data ]]; then
  say "$kind of the compiled model $model ($file, SHA-256 $sha256) on $data_module ($data) at ${commit:-no git commit}"
else
  say "$kind of model $model ($file) at ${commit:-no git commit}"
  if [[ -n $commit ]] && ! git diff --quiet HEAD -- "$(dirname -- "$file")/*.qnt" 2>/dev/null; then
    say "the Quint files of the model's directory differ from that commit (git diff HEAD), as a planted fault makes" \
      "them"
  fi
fi

case $kind in
  typecheck | test) ;;
  *)
    temp=${TEST_TMPDIR:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}}
    traces=${TEST_UNDECLARED_OUTPUTS_DIR:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}/traces}
    work=$(mktemp -d "$temp/quint-check.XXXXXX")
    server_pid=
    # TLC's states can be large; the log and the kept trace hold what a reader needs. A server the transpile
    # started and did not stop, after an interrupt, is stopped here.
    trap 'stop_server; rm -rf -- "$work"' EXIT
    ;;
esac

# The seed of a simulator run or of the tests, drawn where --seed gives none, printed and handed on.
choose_seed() {
  if [[ -z $seed ]]; then
    seed=0x$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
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

# Runs a command, printed first, and sets code to its exit status.
run() {
  say "run: $(shown "$@")"
  local started=$SECONDS
  code=0
  "$@" || code=$?
  say "$(basename -- "$1") ${2-} ended in $((SECONDS - started)) s with exit status $code"
}

# Sets status to the `status` of a Quint --out file, or to nothing where it holds none.
read_status() {
  say "read: jq -r '.status // empty' $(shown "$1")"
  status=$(jq -r '.status // empty' "$1" 2>/dev/null) || status=
}

# Prints Quint's message and errors from an --out file.
explain() {
  if [[ ! -s $1 ]]; then
    say "Quint wrote no output to $1"
    return
  fi
  jq -r '(.message // empty | "Quint: \(.)"), (.errors[]? | "Quint error: \(.explanation // tojson)")' "$1" || true
}

# On a violation: reads the run's trace (--out-itf), and keeps it at the path itf names and prints each state where
# it is a violation's: at least one state, with the `#meta` status `violation`, which Quint 0.35.0 writes for each
# violation its simulator finds. The simulator reports `violation` too where a sample's init gives no state, and
# ends the run there. Where that sample is the first, as where the module's init admits no state, it writes no
# trace, and unreached says so; else it writes an earlier sample's trace, of the status `ok`, and stopped says so.
# Each is empty otherwise. A violation writes no trace either where a state holds the set Int or Nat, which Quint
# cannot write, and logs that the ITF conversion failed; the script cannot show that run's violation.
keep_trace() {
  local written=$work/run.itf.json count= verdict=
  unreached= stopped=
  if [[ -s $written ]]; then
    say "read: jq '.states | length' $(shown "$written"); jq -r '.[\"#meta\"].status // empty' $(shown "$written")"
    count=$(jq '.states | length' "$written" 2>/dev/null) || count=
    verdict=$(jq -r '.["#meta"].status // empty' "$written" 2>/dev/null) || verdict=
  fi
  if [[ ! $count =~ ^[1-9][0-9]*$ ]]; then
    unreached="Quint wrote no trace of a state: the module's init admits no state, so nothing was reached"
  elif [[ $verdict != violation ]]; then
    stopped="its trace breaks nothing, status ${verdict:-none}: a sample's init gave no state and ended the run"
  else
    mv -f -- "$written" "$itf"
    say "the trace, $count states in the Informal Trace Format:"
    jq -c '.states[]' "$itf"
    say "trace: $itf"
  fi
}

# One simulator run of the module with the invariant options given; sets status.
simulate() {
  mkdir -p -- "$traces"
  rm -f -- "$itf" # A trace there is from an earlier run.
  if [[ -n ${GITHUB_OUTPUT-} ]]; then printf 'itf=%s\n' "$itf" >>"$GITHUB_OUTPUT"; fi
  run "$quint" run --seed="$seed" --max-samples="$samples" --max-steps="$steps" --n-threads=1 "$@" \
    --out "$work/run.json" --out-itf "$work/run.itf.json" "$file"
  read_status "$work/run.json"
}

# Whether the server start_server started is the one listening on port: the inode of a listening socket on the
# port, in /proc/net/tcp or /proc/net/tcp6, among that process's own file descriptors (apalache-mc execs its
# java, so the server's pid is the one that binds). A port that answers is not enough: another program can bind
# it between the probe and the server's own bind, and the server prints that it runs before it binds, then ends
# on the bind's failure seconds later.
server_listens() {
  local hex inode fd
  hex=$(printf '%04X' "$port")
  for inode in $(awk -v hex="$hex" '$4 == "0A" { n = split($2, address, ":"); if (address[n] == hex) print $10 }' \
    /proc/net/tcp /proc/net/tcp6 2>/dev/null); do
    for fd in /proc/"$server_pid"/fd/*; do
      [[ $(readlink -- "$fd" 2>/dev/null) == "socket:[$inode]" ]] && return 0
    done
  done
  return 1
}

# Starts an Apalache server for one transpile, on a free port of localhost, and sets port to it once that server
# listens there (server_listens). A port another program takes between the probe and the server's bind ends the
# server, and the script tries another; a server that does not listen after 120 s fails the check, after its log
# is printed.
start_server() {
  local attempt waited
  for attempt in 1 2 3 4 5; do
    port=$((20000 + RANDOM % 40000))
    if (: </dev/tcp/127.0.0.1/"$port") 2>/dev/null; then continue; fi
    say "start: $(shown "$server" server --port="$port") (attempt $attempt)"
    (cd -- "$work" && exec "$server" server --port="$port" >"$work/apalache-server.log" 2>&1) &
    server_pid=$!
    for ((waited = 0; waited < 240; waited++)); do
      if ! kill -0 "$server_pid" 2>/dev/null; then break; fi
      if server_listens; then
        say "the Apalache server listens on localhost:$port"
        return 0
      fi
      sleep 0.5
    done
    if kill -0 "$server_pid" 2>/dev/null; then
      cat -- "$work/apalache-server.log"
      say "the Apalache server did not answer on localhost:$port within 120 s: fail"
      exit 1
    fi
    wait "$server_pid" 2>/dev/null || true
    server_pid=
    say "the Apalache server ended before it answered on localhost:$port; its log:"
    cat -- "$work/apalache-server.log"
  done
  say "no Apalache server answered on any of the 5 ports tried: fail"
  exit 1
}

# Stops the server start_server started, if it runs.
stop_server() {
  if [[ -n ${server_pid-} ]] && kill -0 "$server_pid" 2>/dev/null; then
    kill -- "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  server_pid=
}

# Transpiles the module with --invariant <invariant> to $work/$model.tla, through $QUINT_TLC_COMPILE where it is set
# and else Quint, by an Apalache server of its own (start_server), and fails the check where the transpile fails or
# writes no TLA+ module, naming <expected>, what the check expected.
transpile() {
  local invariant=$1 expected=$2
  local quint_compile=${QUINT_TLC_COMPILE:-$quint}
  command -v -- "$quint_compile" >/dev/null 2>&1 ||
    refuse "no Quint compile at '$quint_compile': set QUINT_TLC_COMPILE to the patched compile that" \
      "'.github/actions/install-model-tools/install.sh --patched-compile' installs, or unset it to transpile with" \
      "Quint"
  # The TLA+ is Quint's standard output, which begins with its `---- MODULE` line; anything else there is
  # Quint's notice of a failure or of a tool it tried to fetch.
  start_server
  local compile=("$quint_compile" compile --target=tlaplus --main "$model" --invariant "$invariant"
    --server-endpoint "localhost:$port" --verbosity=0 "$file")
  say "transpile: $(shown "${compile[@]}")"
  local started=$SECONDS
  if ! "${compile[@]}" >"$work/$model.tla"; then
    cat -- "$work/$model.tla"
    say "quint compile failed after $((SECONDS - started)) s; expected $expected: fail"
    exit 1
  fi
  if [[ $(head -c 4 -- "$work/$model.tla") != ---- ]]; then
    cat -- "$work/$model.tla"
    say "quint compile wrote no TLA+ module after $((SECONDS - started)) s; expected $expected: fail"
    exit 1
  fi
  say "transpiled in $((SECONDS - started)) s"
  stop_server
}

# One TLC run, which the tlc and tlc-data kinds and violate's --tlc-fallback share, with the arguments <expected>
# <trace> <invariant> <keyword> <name>...: transpiles the module with that --invariant, or for tlc-data puts the
# compiled module and the data module beside the wrapper, writes a .cfg with one line of the keyword (INVARIANT or
# PROPERTY) for each name, and for tlc-data a line for each binding of a constant to the data, keeps a violation's
# trace at the trace file, and passes only on the one exit status that expected (hold or violation) and the keyword
# name: 0 for hold, and then only where TLC counted at least one distinct state, 12 for the violation of an
# invariant, and then, where several names may break, only where TLC's output names one of them broken, 13 for that
# of a temporal property.
check_tlc() {
  local expected=$1 trace=$2 invariant=$3 keyword=$4 entry pass=0 counted= named= extends binding
  shift 4
  if [[ $expected == hold ]]; then counted=' with at least one distinct state counted'; fi
  if [[ $expected == violation && $# -gt 1 ]]; then named=', with TLC naming one of them broken'; fi
  if [[ $expected == violation && $keyword == INVARIANT ]]; then pass=12; fi
  if [[ $expected == violation && $keyword == PROPERTY ]]; then pass=13; fi
  if [[ $trace != /* ]]; then trace=$traces/$trace; fi
  trace=$(realpath -m -- "$trace")
  mkdir -p -- "$(dirname -- "$trace")"
  rm -f -- "$trace" # A trace file there is from an earlier run.
  say "TLC: expected $expected, which passes only on TLC's exit $pass$counted$named; $keyword $*; $workers workers," \
    "a heap of $heap; its trace file $trace"

  if [[ $kind == tlc-data ]]; then
    # TLC finds a module that the wrapper extends beside the wrapper, by the module's name.
    cp -- "$file" "$work/$model.tla"
    cp -- "$data" "$work/$data_module.tla"
    extends="$model, $data_module"
    say "the compiled module $model and the data module $data_module, beside the wrapper; $bound"
  else
    transpile "$invariant" "$expected"
    extends=$model
  fi

  # A TLA+ module name may begin with a digit and a Quint module name may not, so the wrapper's name is no
  # module's.
  local wrapper=1_run
  printf -- '---- MODULE %s ----\nEXTENDS %s\n====\n' "$wrapper" "$extends" >"$work/$wrapper.tla"
  {
    printf 'INIT q_init\nNEXT q_step\n'
    for entry in "$@"; do printf '%s %s\n' "$keyword" "$entry"; done
    if [[ $kind == tlc-data ]]; then
      for binding in "${bindings[@]}"; do printf 'CONSTANT %s <- %s\n' "${binding%%=*}" "${binding#*=}"; done
    fi
  } >"$work/$wrapper.cfg"
  mkdir -- "$work/meta"

  local tlc=("$java" "-Xmx$heap" -Xss515m -cp "$jar" tlc2.TLC -deadlock -workers "$workers" -metadir "$work/meta"
    -dumpTrace json "$trace" "$work/$wrapper.tla")
  say "run: $(shown "${tlc[@]}")"
  local started=$SECONDS
  local status
  set +e
  "${tlc[@]}" 2>&1 | tee -- "$work/tlc.out"
  status=${PIPESTATUS[0]}
  set -e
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
  if [[ $status != "$pass" ]]; then
    say "expected $expected, and TLC's exit status $status is not $pass: fail"
    exit 1
  fi
  # TLC's exit 12 does not say which invariant broke, so a run of several that must break passes only where TLC's
  # output names one of them.
  if [[ -n $named && " $* " != *" $broken "* ]]; then
    say "expected violation of one of $*, and TLC names ${broken:-no invariant} broken: fail"
    exit 1
  fi
  # TLC exits 0 too where the module's init admits no state, having checked none, so a hold also needs a count of
  # at least one distinct state: a count with a digit other than 0.
  if [[ $expected == hold && $states != *[1-9]* ]]; then
    say "expected hold, and TLC's exit status is 0 with ${states:-no count of} distinct states: TLC checked no" \
      "state, so the module's init admits no state, and a hold over no state checks nothing: fail"
    exit 1
  fi
  say "expected $expected, TLC's exit status $pass: pass"
}

case $kind in
  typecheck)
    run "$quint" typecheck "$file"
    [[ $code == 0 ]] || { say "quint typecheck: fail"; exit 1; }
    say "quint typecheck: pass"
    ;;

  test)
    choose_seed
    run "$quint" test --seed="$seed" --max-samples="$samples" "$file"
    [[ $code == 0 ]] || { say "quint test: fail"; exit 1; }
    say "quint test: pass"
    ;;

  hold)
    say "hold: ${properties[*]}, together, in $samples samples of $steps steps on one thread"
    choose_seed
    # One run of several properties does not say which broke, so only a run of one names its property.
    if [[ ${#properties[@]} == 1 ]]; then
      label_of "${properties[0]}"
      itf=$traces/$model-hold-$label-$seed.itf.json
    else
      itf=$traces/$model-hold-$seed.itf.json
    fi
    simulate --invariants "${properties[@]}"
    case $status in
      ok) say "status ok, expected ok: pass" ;;
      violation)
        keep_trace
        # A run that a sample's init ended did not run its bounds, so a hold fails it too.
        if [[ -n $unreached$stopped ]]; then
          say "status violation, but $unreached$stopped; expected ok: fail"
          exit 1
        fi
        broken=${properties[*]}
        [[ ${#properties[@]} == 1 ]] || broken="at least one of $broken"
        say "status violation: the trace's last state breaks $broken; expected ok: fail"
        exit 1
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
    itf=$traces/$model-violate-$label-$seed.itf.json
    simulate --invariant="$property"
    case $status in
      violation)
        keep_trace
        # No TLC run follows a violation with no trace of a state: where the init admits no state, TLC checks the
        # same init.
        if [[ -n $unreached ]]; then
          say "status violation, but $unreached; expected violation: fail"
          exit 1
        fi
        if [[ -z $stopped ]]; then
          say "status violation, expected violation: pass"
          exit 0
        fi
        # The init gives states, so TLC can give the verdict that the run, like `ok`, does not.
        say "status violation, but $stopped, so the simulator gave no verdict"
        ;;
      ok)
        say "status ok: the simulator gave no verdict, since none of its $samples samples of $steps steps broke" \
          "$property, and a search that finds no trace shows nothing about whether one exists"
        ;;
      *)
        explain "$work/run.json"
        say "status ${status:-none} in Quint's --out, expected violation: fail"
        exit 1
        ;;
    esac
    if [[ -z $fallback ]]; then
      say "expected violation, and with no --tlc-fallback nothing else decides: fail"
      exit 1
    fi
    say "so TLC decides (--tlc-fallback): the transpile writes $property as q_inv, the one INVARIANT TLC checks"
    need_tlc
    check_tlc violation "$model-violate-$label-tlc.json" "$property" INVARIANT q_inv
    ;;

  tlc | tlc-data)
    need_tlc
    # A temporal property is checked alone, with no INVARIANT line, so that no broken invariant stands for it.
    if [[ -n $temporal ]]; then
      check_tlc "$expected" "$trace" true PROPERTY "${properties[@]}"
    else
      check_tlc "$expected" "$trace" true INVARIANT "${properties[@]}"
    fi
    ;;

  compile)
    need_tlc
    transpile true "a TLA+ module"
    mkdir -p -- "$(dirname -- "$out")"
    mv -f -- "$work/$model.tla" "$out"
    sha256=$(sha256sum -- "$out" | cut -d ' ' -f 1)
    printf '%s  %s\n' "$sha256" "$model.tla" >"$out.sha256"
    if [[ -n ${GITHUB_OUTPUT-} ]]; then printf 'sha256=%s\n' "$sha256" >>"$GITHUB_OUTPUT"; fi
    say "compiled: $out, $(wc -c <"$out") bytes, SHA-256 $sha256 (also in $out.sha256): pass"
    ;;
esac
