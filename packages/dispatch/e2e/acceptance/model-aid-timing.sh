#!/usr/bin/env bash
# Reads in production how soon Rewrite and Define showed people their words, by build, for each
# aid a file of model-aid-timing.d/ names (`<aid>.env`: RUM_AID and RECORD_AID, the aid's value in
# the page's RUM action and in the server's run record; SHOWN_OUTCOME, the run record's outcome
# of a run whose words were stored; READY, how many shown presses make an after window ready).
#
# Two modes, each over the last DAYS days (30 unless set):
# - `visible`: the page's RUM action `dispatch.model-aid`, read with `pup rum events` in the RUM
#   environment RUM_ENV and split by its `web_build`, the page's entry chunk path. Its outcomes are
#   `shown`, `failed` and `abandoned`; its times `first_word_ms` and `whole_ms`, which only a shown
#   press carries.
# - `server`: the run records, the lines `msg="dispatch: model aid run"` of Dispatch's container
#   logs in the project LOGGING_PROJECT, read with `gcloud logging read` and split by their `build`,
#   the server's commit. Its outcomes are the record's own; its times `first_text_ms` and
#   `whole_ms` of each run whose outcome is SHOWN_OUTCOME, and `refined_ms` of each that refined;
#   and `queued_ms`, how long each run's model calls waited for the pacer, with how many runs
#   waited at all, over the records that carry it: a build before the record carried it prints
#   `queued: not recorded`.
#
# AFTER_BUILD names the after window's builds and BEFORE_BUILD the before window's, each a build or
# several split by commas; BEFORE_BUILD may be `none`, where no build before records the measure.
# FIXTURE, where set, names a directory whose saved answers the script reads in place of the
# network: `rum-<aid>.json`, a `pup rum events` answer, and `log-<aid>.txt`, the text of the log
# lines, one a line. A file it lacks is a read that failed.
#
# SPLIT, in `visible` mode with AID, names a field of the aid's RUM action that is true or not, and
# splits the after window's shown presses by it: `instructions`, which a press of Rewrite sends
# true where the person gave instructions (dispatch://INFRA-8756, check c-speed). A press whose
# field is not true, a build's that sends no such field included, is a press without. The split
# decides once 10 shown presses stand on each side, and passes where the p90 of first_word_ms and
# of whole_ms with the field are each within 1,000 ms of the p90 without (R6 of INFRA-8756).
#
# Output: for each aid and window, one line with the aid, the window's builds, the count of each
# outcome, the failed share and the p50 and p90 of each time, a p90 being the value at rank
# ceil(0.9 n) of the values in ascending order; with fewer than 10 values that is the largest, and
# the line says so. A failed or abandoned press enters no time. Then a line that says whether the
# after window is ready: READY shown presses or more. With SPLIT, then a line for each side and one
# that says whether the split passes; or, before it decides, one line of each side's count and
# `not decided`, which begins `no <field> used yet` while no shown press has the field.
#
# Exit codes: 0 every after window read is ready (a before window may be `none`), and a SPLIT
# passes; 4 a SPLIT decided and fails; 3 an after window is not ready, with when to read again, or
# a SPLIT has not decided; 2 the script cannot measure, printing UNKNOWN and what it could not read
# (an input unset or malformed, a read that failed, a RUM answer cut short, a read that found no
# record of the aid at all, RUM actions of the aid none of which is in RUM_ENV, records none of
# which names its build, or a before window BEFORE_BUILD names that holds no record). A window that
# enumerated nothing because its read failed, found nothing, or a filter dropped all it read is a
# 2, never a 0, a 3 or a 4. Exit 2 comes before exit 4, and exit 4 before exit 3.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: RUM_ENV=<RUM environment> AFTER_BUILD=<web build[,...]> BEFORE_BUILD=<web build[,...]|none> \
         [DAYS=30] [AID=<aid> [SPLIT=<field>]] [FIXTURE=<dir>] model-aid-timing.sh visible
       LOGGING_PROJECT=<project of the container logs> AFTER_BUILD=<commit[,...]> \
         BEFORE_BUILD=<commit[,...]|none> [DAYS=30] [AID=<aid>] [FIXTURE=<dir>] model-aid-timing.sh server
       (AID reads one aid's file of model-aid-timing.d/, every aid's where unset)
USAGE
}

# unknown WHY: the script cannot measure (exit 2).
unknown() {
  printf 'UNKNOWN: %s\n' "$1"
  exit 2
}

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly here
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$here/lib.sh"

readonly mode="${1:-}"
case "$mode" in
  visible) required=(RUM_ENV AFTER_BUILD BEFORE_BUILD) ;;
  server) required=(LOGGING_PROJECT AFTER_BUILD BEFORE_BUILD) ;;
  *)
    usage
    unknown "the mode is '$mode', not visible or server"
    ;;
esac
for variable in "${required[@]}"; do
  [[ -n "${!variable:-}" ]] || unknown "$variable is unset"
done
readonly days="${DAYS:-30}"
[[ "$days" =~ ^[1-9][0-9]*$ ]] || unknown "DAYS is $days, not a whole number of days"
[[ "$AFTER_BUILD" != none ]] || unknown "AFTER_BUILD is none: name the after window's builds"
if [[ -n "${SPLIT:-}" ]]; then
  [[ "$SPLIT" =~ ^[a-z_]+$ ]] || unknown "SPLIT is $SPLIT, not the name of a field of the RUM action"
  [[ "$mode" == visible ]] ||
    unknown "SPLIT splits the page's RUM actions; the server's run records carry no $SPLIT field"
  [[ -n "${AID:-}" ]] || unknown "SPLIT needs AID: name the aid whose RUM actions carry $SPLIT"
fi
# How many shown presses each side of a SPLIT needs before it decides, and how far apart its two
# p90s may be (R6 of INFRA-8756).
readonly split_each=10 split_within_ms=1000
if [[ -n "${FIXTURE:-}" ]]; then
  [[ -d "$FIXTURE" ]] || unknown "FIXTURE names $FIXTURE, which is no directory"
  needed=(jq)
elif [[ "$mode" == visible ]]; then
  needed=(jq pup)
else
  needed=(date gcloud jq)
fi
for command in "${needed[@]}"; do
  command -v "$command" >/dev/null || unknown "the command $command, which this read needs, is not on PATH"
done

if [[ -n "${AID:-}" ]]; then
  aid_files=("$here/model-aid-timing.d/$AID.env")
  [[ -f "${aid_files[0]}" ]] || unknown "no file model-aid-timing.d/$AID.env names the aid $AID"
else
  aid_files=("$here"/model-aid-timing.d/*.env)
fi

work_dir
trap 'rm -rf "$work"' EXIT

# rum_read AID: the RUM actions of AID's presses in RUM_ENV into $work/records, one JSON object a
# line ({build, at, outcome, first_word_ms, whole_ms, split}, `split` whether the action's SPLIT
# field is true, null without SPLIT). A read that fails, an answer that is not done, one with a page
# after it, or one whose actions of AID are all outside RUM_ENV, cannot measure.
rum_read() {
  local answer="$work/rum.json"
  if [[ -n "${FIXTURE:-}" ]]; then
    cp "$FIXTURE/rum-$1.json" "$answer" 2>/dev/null || unknown "the RUM actions of $1: no saved answer $FIXTURE/rum-$1.json"
  else
    pup rum events --no-agent --output json --from "${days}d" --limit 1000 \
      --query "@type:action @action.type:custom @action.target.name:\"dispatch.model-aid\" @context.aid:$1" \
      >"$answer" 2>"$work/pup" ||
      unknown "the RUM actions of $1: pup rum events failed: $(head -c 600 "$work/pup" | tr '\n' ' ')"
  fi
  jq -e '.meta.status == "done" and .meta.page.after == null and (.data | type) == "array"' \
    "$answer" >/dev/null ||
    unknown "the RUM actions of $1: the answer is not one whole page of events"
  local actions
  actions="$(jq --arg aid "$1" '[.data[].attributes.attributes
    | select(.action.target.name == "dispatch.model-aid" and .context.aid == $aid)] | length' "$answer")"
  jq -c --arg env "env:$RUM_ENV" --arg aid "$1" --arg field "${SPLIT:-}" '
    .data[] | .attributes as $outer | $outer.attributes as $event
    | select(($outer.tags | index($env)) and $event.action.target.name == "dispatch.model-aid"
        and $event.context.aid == $aid)
    | {build: $event.context.web_build, at: ($outer.timestamp | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601),
       outcome: $event.context.outcome,
       first_word_ms: (if $event.context.outcome == "shown" then $event.context.first_word_ms else null end),
       whole_ms: (if $event.context.outcome == "shown" then $event.context.whole_ms else null end),
       split: (if $field == "" then null else $event.context[$field] == true end)}
  ' "$answer" >"$work/records"
  if ((actions > 0)) && [[ ! -s "$work/records" ]]; then
    unknown "the RUM actions of $1: none of the $actions read is tagged env:$RUM_ENV; check RUM_ENV"
  fi
}

# record_read AID SHOWN: the run records of AID into $work/records ({build, at, outcome,
# first_text_ms, whole_ms, refined_ms, queued_ms}), the words' times only of a run whose outcome is
# SHOWN, and queued_ms of every run whose record carries it. A read that fails cannot measure.
record_read() {
  if [[ -n "${FIXTURE:-}" ]]; then
    cp "$FIXTURE/log-$1.txt" "$work/log" 2>/dev/null || unknown "the run records of $1: no saved lines $FIXTURE/log-$1.txt"
  else
    # container_log ends its shell on a failed read; its subshell's end is this script's UNKNOWN.
    (container_log --format='value(textPayload)' 'textPayload:"msg=\"dispatch: model aid run\""' \
      "textPayload:\"aid=$1 \"" "timestamp>=\"$(stamp "$(($(date -u +%s) - days * 86400))")\"") ||
      unknown "the run records of $1: gcloud logging read failed"
  fi
  jq -Rc --arg aid "$1" --arg shown "$2" '
    select(test("msg=\"dispatch: model aid run\""))
    | [scan("([a-z_]+)=(\"[^\"]*\"|[^ ]*)") | {(.[0]): .[1]}] | add
    | select(.aid == $aid)
    | {build, at: (.started | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601), outcome,
       first_text_ms: (if .outcome == $shown then (.first_text_ms | tonumber) else null end),
       whole_ms: (if .outcome == $shown then (.whole_ms | tonumber) else null end),
       refined_ms: (if .outcome == $shown and (.refined_ms | tonumber) > 0 then (.refined_ms | tonumber) else null end),
       queued_ms: (if .queued_ms == null then null else (.queued_ms | tonumber) end)}
  ' "$work/log" >"$work/records" || unknown "the run records of $1: a line is not one the server writes"
}

# window AID LABEL BUILDS TIMES SHOWN: prints the window's line, and sets `shown`, `first_at` and
# `rows`: the count of shown presses, the epoch second of the window's first record, and the count
# of its records. A press failed where the page drew its failure; a run failed where its outcome is
# not SHOWN, since a run whose rewrite was not applied left the person a failure too.
window() {
  local line
  line="$(jq -rs --arg mode "$mode" --arg aid "$1" --arg label "$2" --arg builds "$3" --arg times "$4" --arg shown "$5" '
    ($builds | split(",")) as $wanted
    | map(select(.build as $b | $wanted | index($b))) as $rows
    | def figure($name):
        [$rows[] | .[$name] | select(. != null)] | sort as $v | ($v | length) as $n
        | if $n == 0 then "\($name) none"
          else "\($name) p50 \($v[(($n * 0.5) | ceil) - 1]) p90 \($v[(($n * 0.9) | ceil) - 1])"
            + (if $n < 10 then " (the largest: \($n) values)" else "" end)
          end;
    ($rows | group_by(.outcome) | map("\(.[0].outcome) \(length)") | join(", ")) as $counts
    | ($rows | length) as $all
    | ([$rows[] | select(if $mode == "server" then .outcome != $shown else .outcome == "failed" end)]
        | length) as $failed
    | ([$rows[] | select(.outcome == $shown)] | length) as $shownCount
    | "\($aid) \($label) \($builds): \(if $all == 0 then "no record" else $counts end); "
      + "failed share \(if $all == 0 then "none" else "\(($failed * 1000 / $all | round) / 10)%" end); "
      + ([$times | split(" ")[] | figure(.)] | join("; "))
      + (if $mode != "server" then ""
         else [$rows[] | .queued_ms | select(. != null)] as $q
           | if ($q | length) == 0 then "; queued: not recorded"
             else "; \(figure("queued_ms")), waited in \([$q[] | select(. > 0)] | length) of \($q | length) runs"
             end
         end)
      + "\t\($shownCount)\t\([$rows[].at] | min // 0)\t\($all)"
  ' "$work/records")"
  printf '%s\n' "${line%%$'\t'*}"
  IFS=$'\t' read -r shown first_at rows <<<"${line#*$'\t'}"
}

# split_window AID BUILDS FIELD: the shown presses of AID in the window BUILDS, split by FIELD
# (`split` of each record): a line for each side and the verdict once `split_each` shown presses
# stand on each side, else one line of each side's count. Sets `verdict`: pass, fail or open.
split_window() {
  local out
  out="$(jq -rs --arg aid "$1" --arg builds "$2" --arg field "$3" \
    --argjson each "$split_each" --argjson within "$split_within_ms" '
    ($builds | split(",")) as $wanted
    | [.[] | select((.build as $b | $wanted | index($b)) and .outcome == "shown")] as $shown
    | [$shown[] | select(.split == true)] as $with
    | [$shown[] | select(.split != true)] as $without
    | def rank($v; $q): $v[(($v | length) * $q | ceil) - 1];
      def times($rows; $name): [$rows[] | .[$name]] | sort;
      def side($rows; $label):
        "\($aid) after \($builds) \($label) \($field): shown \($rows | length); "
        + ([("first_word_ms", "whole_ms") as $name | times($rows; $name) as $v
            | "\($name) p50 \(rank($v; 0.5)) p90 \(rank($v; 0.9))"] | join("; "));
      def counts: "shown \($with | length) with, \($without | length) without";
    if ($with | length) == 0 then
      "\($aid) after \($builds) by \($field): no \($field) used yet: \(counts); not decided\topen"
    elif ($with | length) < $each or ($without | length) < $each then
      "\($aid) after \($builds) by \($field): \(counts); not decided: it needs \($each) shown with \($field) and \($each) without\topen"
    else
      [("first_word_ms", "whole_ms") as $name
        | {name: $name, apart: (rank(times($with; $name); 0.9) - rank(times($without; $name); 0.9))}]
      as $apart
      | (all($apart[]; (if .apart < 0 then -.apart else .apart end) <= $within)) as $passes
      | side($with; "with") + "\n" + side($without; "without") + "\n"
        + "\($aid) by \($field): "
        + (if $passes then "passes: each p90 with \($field) is within \($within) ms of the one without"
           else "fails: a p90 with \($field) is more than \($within) ms from the one without" end)
        + " (" + ([$apart[] | "\(.name) \(if .apart >= 0 then "+" else "" end)\(.apart) ms"] | join(", "))
        + ")\t" + (if $passes then "pass" else "fail" end)
    end
  ' "$work/records")"
  printf '%s\n' "${out%$'\t'*}"
  verdict="${out##*$'\t'}"
}

status=0
for file in "${aid_files[@]}"; do
  [[ -f "$file" ]] || unknown "no file of model-aid-timing.d/ names an aid"
  RUM_AID='' RECORD_AID='' SHOWN_OUTCOME='' READY=''
  # shellcheck disable=SC1090 # an aid file of model-aid-timing.d/, as AID or the directory names it
  . "$file"
  [[ -n "$RUM_AID" && -n "$RECORD_AID" && -n "$SHOWN_OUTCOME" && "$READY" =~ ^[1-9][0-9]*$ ]] ||
    unknown "$file does not name RUM_AID, RECORD_AID, SHOWN_OUTCOME and READY"
  if [[ "$mode" == visible ]]; then
    aid="$RUM_AID" shown_outcome=shown times='first_word_ms whole_ms'
    rum_read "$aid"
  else
    aid="$RECORD_AID" shown_outcome="$SHOWN_OUTCOME" times='first_text_ms whole_ms refined_ms'
    record_read "$aid" "$shown_outcome"
  fi
  read_count="$(wc -l <"$work/records")"
  # Nothing read at all is no window still to fill: a wrong project or environment reads the same.
  if ((read_count == 0)); then
    if [[ "$mode" == visible ]]; then
      unknown "the RUM actions of $aid: none was read in the last $days days; check RUM_ENV and DAYS"
    fi
    unknown "the run records of $aid: none was read in the last $days days; check LOGGING_PROJECT and DAYS"
  fi
  if ! jq -se 'any(.[]; (.build // "") != "")' "$work/records" >/dev/null; then
    unknown "the records of $aid: none of the $read_count read names its build; check where the build is read"
  fi
  if [[ "$BEFORE_BUILD" == none ]]; then
    printf '%s before: none (BEFORE_BUILD is none: no build before the after window records this measure)\n' "$aid"
  else
    window "$aid" before "$BEFORE_BUILD" "$times" "$shown_outcome"
    if ((rows == 0)); then
      unknown "the before window of $aid holds no record of $BEFORE_BUILD among the $read_count read; check BEFORE_BUILD"
    fi
  fi
  window "$aid" after "$AFTER_BUILD" "$times" "$shown_outcome"
  if ((shown >= READY)); then
    printf '%s: the after window is ready: %d shown of the %d it needs\n' "$aid" "$shown" "$READY"
  else
    if ((shown == 0)); then
      when='in a day'
    else
      now="$(date -u +%s)"
      when="after $(stamp "$((now + (READY - shown) * (now - first_at) / shown))"), at the rate of its $shown since $(stamp "$first_at")"
    fi
    printf '%s: the after window is not ready: %d shown of the %d it needs; read again %s\n' \
      "$aid" "$shown" "$READY" "$when"
    status=3
  fi
  if [[ -n "${SPLIT:-}" ]]; then
    split_window "$aid" "$AFTER_BUILD" "$SPLIT"
    if [[ "$verdict" == fail ]]; then
      status=4
    elif [[ "$verdict" == open && "$status" != 4 ]]; then
      status=3
    fi
  fi
done
exit "$status"
