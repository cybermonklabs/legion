#!/usr/bin/env bash

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: requirement-inventory.sh --base <Dispatch address> (--project <KEY>... | --all-projects) [--jobs 1|2]
       The credential is DISPATCH_TOKEN=<bearer> or DISPATCH_TOKEN_FILE=<file holding the bearer>, or the
       session's own through `dispatch proxy`, which sets DISPATCH_PROXY_SOCKET:
         DISPATCH_URL=<the same address> DISPATCH_TOKEN_BROKER=1 dispatch proxy --socket "$(mktemp -d)/d.sock" -- \
           bash requirement-inventory.sh --base <the same address> --all-projects
USAGE
}

# The inventory of INFRA-1098 R7 (plan step S3.9): each requirement and check block in the documents of
# each issue that is not done and has no parent issue, and what the conversion does with it. Standard
# output is tab-separated records, each named by its first field:
#   block    project issue document block type links approved approved_version plan basis
#   issue    project issue status documents typed_blocks
#   unknown  project issue why
#   project  project open_parents with_blocks blocks converted redrawn already unknown_issues
# links is yes where the block's words hold the address of an ask, a comment or a message of its issue.
# approved is yes, changed or no for a block that the document's newest approved version holds with the
# same words, with other words, or not at all, and none for a document that no review approved. plan is
# already where a requirement or check node of the issue holds the block's words or names its address;
# converted where its words cite a conversation node of the issue (an answered ask, a person's comment
# or message, or an agent's one that a person answered), or, for a check, where a requirement it serves
# converts or is a node; and redrawn otherwise: the block goes back to the issue's owner. basis says why.
# It exits 0 when every block is a node already or is redrawn, 1 while a block waits for the conversion
# (each named on standard error), and 2 (UNKNOWN) when a page of the list or an issue could not be read,
# or when it counted no issue or no block.

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

readonly script="${BASH_SOURCE[0]}"
readonly max_time_s=120 attempts=7 longest_pause_s=60 list_page=250

# get reads one path of the API into a file. It retries 429, 5xx and a failed connection after a
# doubling pause, or the longer pause Retry-After names; it answers 1, with $why, on any other status
# and when the retries run out.
get() {
  local path="$1" out="$2" attempt=1 pause=2 after
  local -a via
  if [[ -n "$socket" ]]; then
    via=(--unix-socket "$socket" "http://dispatch$path")
  else
    via=(-H "@$work/auth" "$base$path")
  fi
  while :; do
    code="$(curl --compressed --max-time "$max_time_s" -sS -o "$out" -D "$out.h" -w '%{http_code}' \
      "${via[@]}" 2>"$out.e")" || true
    [[ "$code" =~ ^[0-9]{3}$ ]] || code=000
    [[ "$code" != 200 ]] || return 0
    case "$code" in
      429 | 5?? | 000) ;;
      *)
        why="GET $path answered HTTP $code: $(head -c 300 "$out" 2>/dev/null | tr '\t\n' '  ')"
        return 1
        ;;
    esac
    if ((attempt == attempts)); then
      why="GET $path answered HTTP $code $attempts times: $(head -c 300 "$out" 2>/dev/null | tr '\t\n' '  ') $(head -c 200 "$out.e" 2>/dev/null | tr '\t\n' '  ')"
      return 1
    fi
    after="$(tr -d '\r' <"$out.h" 2>/dev/null | sed -n 's/^[Rr]etry-[Aa]fter: *\([0-9][0-9]*\)$/\1/p')" || after=''
    if [[ "$after" =~ ^[0-9]+$ ]] && ((after > pause)); then
      pause=$((after < longest_pause_s ? after : longest_pause_s))
    fi
    sleep "$pause"
    pause=$((pause * 2 < longest_pause_s ? pause * 2 : longest_pause_s))
    attempt=$((attempt + 1))
  done
}

# number reads one count of a JSON answer into the variable it names, or answers 1 with $why.
number() {
  local value
  value="$(jq -r "$2" "$3" 2>/dev/null)" || value=''
  [[ "$value" =~ ^[0-9]+$ ]] || {
    why="$4 holds no count at $2: $(head -c 300 "$3" 2>/dev/null | tr '\t\n' '  ')"
    return 1
  }
  printf -v "$1" '%s' "$value"
}

# next_link is the path of the rel="next" link of an answer's headers, empty where it has none.
next_link() {
  local line pattern='<([^>]*)>; *rel="next"'
  line="$(tr -d '\r' <"$1" | sed -n 's/^[Ll]ink: *//p')"
  if [[ "$line" =~ $pattern ]]; then
    line="${BASH_REMATCH[1]}"
    [[ "$line" != http*://* ]] || line="/${line#*://*/}"
    printf '%s' "$line"
  fi
}

# in_scope keeps the issue rows (key, status, parent) of the projects named.
in_scope() {
  if ((all_projects)); then
    cat
  else
    awk -F'\t' -v keys="${projects[*]}" '
      BEGIN { n = split(keys, k, " "); for (i = 1; i <= n; i++) keep[k[i]] = 1 }
      { project = $1; sub(/-[0-9]+$/, "", project); if (project in keep) print }'
  fi
}

open_parents() { in_scope <"$1" | awk -F'\t' '$2 != "done" && $3 == "" { print $1 }' | LC_ALL=C sort -u; }

unpaged_rows() {
  get /api/v1/issues "$work/unpaged.json" || cannot_measure "UNKNOWN: the unpaged issue list could not be read: $why"
  jq -r 'if type == "array" then .[] | [.key, .status, (.parent // "")] | @tsv else error("no list") end' \
    "$work/unpaged.json" >"$1" 2>"$work/jq" ||
    cannot_measure "UNKNOWN: the unpaged issue list is no list of issues: $(head -c 300 "$work/unpaged.json")"
  rm -f "$work/unpaged.json"
}

paged_rows() {
  local path="/api/v2/issues?limit=$list_page&continuation=true$project_query" page=0 total='' rows
  : >"$1"
  while [[ -n "$path" ]]; do
    page=$((page + 1))
    get "$path" "$work/page" || cannot_measure "UNKNOWN: page $page of the issue list could not be read: $why"
    jq -r 'if (.items | type) == "array" then .items[] | [.key, .status, (.parent // "")] | @tsv
      else error("no items") end' "$work/page" >>"$1" 2>"$work/jq" ||
      cannot_measure "UNKNOWN: page $page of the issue list holds no items: $(head -c 300 "$work/page")"
    [[ -n "$total" ]] || number total .total "$work/page" 'the first page of the issue list' ||
      cannot_measure "UNKNOWN: $why"
    path="$(next_link "$work/page.h")"
  done
  rows="$(wc -l <"$1")"
  ((rows == total)) ||
    cannot_measure "UNKNOWN: the issue list answered $rows rows in $page pages, and its first page counted $total"
  printf 'the paged issue list: %d issues in %d pages, as its first page counted\n' "$rows" "$page" >&2
}

# each_page reads every page of an {items, total} list of the API, one JSON line per item through a
# jq filter.
each_page() {
  local path="$1" filter="$2" out="$3" offset=0 total count separator='?'
  [[ "$path" != *\?* ]] || separator='&'
  : >"$out"
  while :; do
    get "$path${separator}limit=200&offset=$offset" "$dir/page" || return 1
    jq -c ".items[] | $filter" "$dir/page" >>"$out" 2>"$dir/jq" || {
      why="GET $path answered no list: $(head -c 300 "$dir/page" | tr '\t\n' '  ')"
      return 1
    }
    number total .total "$dir/page" "GET $path" || return 1
    number count '.items | length' "$dir/page" "GET $path" || return 1
    offset=$((offset + count))
    if ((count == 0 || offset >= total)); then
      break
    fi
  done
  ((offset == total)) || {
    why="GET $path answered $offset rows, and its list counted $total"
    return 1
  }
}

read_documents() {
  local offset=0 total count
  : >"$dir/documents.jsonl"
  while :; do
    get "/api/v2/issues/$key/artifacts?include=text,blocks&limit=20&offset=$offset" "$dir/page" || return 1
    jq -c '.items[]' "$dir/page" >>"$dir/documents.jsonl" 2>"$dir/jq" || {
      why="the documents of $key are no list: $(head -c 300 "$dir/page" | tr '\t\n' '  ')"
      return 1
    }
    number total .total "$dir/page" "the documents of $key" || return 1
    number count '.items | length' "$dir/page" "the documents of $key" || return 1
    offset=$((offset + count))
    if ((count == 0 || offset >= total)); then
      break
    fi
  done
  ((offset == total)) || {
    why="the documents of $key answered $offset rows, and their list counted $total"
    return 1
  }
}

# read_approved writes, for each document that holds a typed block, the block tokens of its newest
# approved version: that of its approval where it stands approved, else the highest version that a
# review approved.
read_approved() {
  local id state version kind
  : >"$dir/approved.jsonl"
  jq -r '[.id, (.approval.state // ""), (.approval.version // "" | tostring), (.approval.kind // "")] | @tsv' \
    "$dir/typed.jsonl" >"$dir/approvals.tsv" 2>"$dir/jq" || {
    why="the approvals of the documents of $key could not be read: $(head -c 300 "$dir/jq")"
    return 1
  }
  while IFS=$'\t' read -r id state version kind; do
    case "$state" in
      '' | draft) continue ;;
      approved) ;;
      *)
        each_page "/api/v2/artifacts/$id/reviews" 'select(.state == "approved") | [.version, (.kind // "")]' \
          "$dir/reviews.jsonl" || return 1
        version="$(jq -rs 'max_by(.[0]) // empty | .[0]' "$dir/reviews.jsonl")" || version=''
        kind="$(jq -rs 'max_by(.[0]) // empty | .[1]' "$dir/reviews.jsonl")" || kind=''
        [[ -n "$version" ]] || continue
        ;;
    esac
    [[ "$version" =~ ^[0-9]+$ ]] || {
      why="document $id of $key stands $state with no version"
      return 1
    }
    get "/api/v2/artifacts/$id/versions/$version?include=blocks" "$dir/page" || return 1
    jq -c --arg id "$id" --arg kind "$kind" \
      '{document: $id, version: .number, kind: $kind, tokens: ([.blocks[]? | {key: .id, value: .token}] | from_entries)}' \
      "$dir/page" >>"$dir/approved.jsonl" 2>"$dir/jq" || {
      why="version $version of document $id of $key is no version: $(head -c 300 "$dir/page" | tr '\t\n' '  ')"
      return 1
    }
  done <"$dir/approvals.tsv"
}

# read_nodes writes the requirement and check nodes of the issue's conversation tree that stand
# proposed or settled. A cursor that a change of the tree made stale starts the read again.
read_nodes() {
  local cursor attempt pages
  for attempt in 1 2 3; do
    : >"$dir/nodes.jsonl"
    cursor='' pages=0
    while :; do
      if ! get "/api/v2/issues/$key/tree?view=conversation${cursor:+&cursor=$(q "$cursor")}" "$dir/page"; then
        [[ "$code" == 400 && -n "$cursor" ]] && continue 2
        return 1
      fi
      jq -c '.nodes[] | select((.kind == "requirement" or .kind == "check") and
        (.state == "proposed" or .state == "settled")) | {kind, id, text, informed_by: (.informed_by // [])}' \
        "$dir/page" >>"$dir/nodes.jsonl" 2>"$dir/jq" || {
        why="the conversation tree of $key is no tree: $(head -c 300 "$dir/page" | tr '\t\n' '  ')"
        return 1
      }
      cursor="$(jq -r '.cursor // empty' "$dir/page")" || {
        why="the conversation tree of $key holds no cursor"
        return 1
      }
      [[ -n "$cursor" ]] || return 0
      pages=$((pages + 1))
      ((pages < 1000)) || {
        why="the conversation tree of $key ran past 1000 pages"
        return 1
      }
    done
  done
  why="the conversation tree of $key changed under each of $attempt reads"
  return 1
}

read_conversation() {
  each_page "/api/v2/issues/$key/asks?state=all" \
    '{id, answered: (.answer != null and ((.answer.user // "") != ""))}' "$dir/asks.jsonl" || return 1
  each_page "/api/v2/issues/$key/comments" \
    '{id, person: (.author.kind == "user"), deleted: (.deleted_at != null), reply_to, answers}' \
    "$dir/comments.jsonl" || return 1
  each_page "/api/v2/issues/$key/messages" \
    '(., (.replies // [])[]) | {id, person: (.author.kind == "user"), deleted: (.deleted_at != null),
      in_reply_to, replied: any((.replies // [])[]; .author.kind == "user" and .deleted_at == null)}' \
    "$dir/messages.jsonl"
}

# shellcheck disable=SC2016 # the filter names jq variables, not shell ones
readonly classify='
def norm: gsub("\\s+"; " ") | ltrimstr(" ") | rtrimstr(" ");
def width: if . < 128 then 1 elif . < 2048 then 2 elif . < 65536 then 3 else 4 end;
def cpindex($offsets):
  ($offsets | map({key: tostring, value: true}) | from_entries) as $want
  | explode as $c
  | reduce range(0; ($c | length) + 1) as $i ({b: 0, m: {}};
      (if $want[.b | tostring] then .m[.b | tostring] = $i else . end)
      | if $i < ($c | length) then .b += ($c[$i] | width) else . end)
  | .m;
def worded:
  .markdown as $md
  | if ($md | utf8bytelength) == ($md | length) then .blocks |= map(.words = $md[.from:.to])
    else ([.blocks[] | .from, .to] | unique) as $offsets | ($md | cpindex($offsets)) as $m
      | .blocks |= map(.words = $md[$m[.from | tostring]:$m[.to | tostring]])
    end;
def body:
  split("\n")
  | if length > 0 and (.[0] | test("^:{3,}")) then .[1:] else . end
  | if length > 0 and (.[-1] | test("^:{3,}\\s*$")) then .[:-1] else . end
  | join("\n") | norm;
def links:
  [match("dispatch://" + $key + "/(ask|comment|message)/([0-9A-Za-z-]+)"; "g")
    | "dispatch://\($key)/\(.captures[0].string)/\(.captures[1].string)"];
def addresses($doc; $id):
  ["dispatch://\($key)/artifact/\($doc.slug)#b-\($id)"]
  + (if $doc.primary then ["dispatch://\($key)/spec#b-\($id)"] else [] end);
def cited: [range(0; .links | length) as $i | "\(.links[$i]) (\(.why[$i]))"] | join(", ");
($asks | map({key: .id, value: .}) | from_entries) as $ask
| ($comments | map({key: .id, value: .}) | from_entries) as $comment
| ([$comments[] | select(.person and (.deleted | not)) | .reply_to, .answers | select(type == "string")]
    | map({key: ., value: true}) | from_entries) as $answered_comment
| ($messages | map({key: .id, value: .}) | from_entries) as $message
| ([$messages[] | select(.person and (.deleted | not)) | .in_reply_to | select(type == "string")]
    | map({key: ., value: true}) | from_entries) as $answered_message
| ($approved | map({key: .document, value: .}) | from_entries) as $approval
| ($nodes | map({key: "\(.kind)/\(.id)", value: .}) | from_entries) as $node
| def source:
    split("/") as $part
    | $part[3] as $kind | $part[4] as $id
    | if $kind == "ask" then
        $ask[$id] as $a
        | if $a == null then "names no ask of the issue"
          elif $a.answered then true
          else "an ask no person answered" end
      elif $kind == "comment" then
        $comment[$id] as $c
        | if $c == null then "names no comment of the issue"
          elif $c.deleted then "a deleted comment"
          elif $c.person or $answered_comment[$id] then true
          else "an agent comment no person answered" end
      else
        $message[$id] as $m
        | if $m == null then "names no message of the issue"
          elif $m.deleted then "a deleted message"
          elif $m.person or $m.replied or $answered_message[$id] then true
          else "an agent message no person answered" end
      end;
  def served:
    [(.attributes // [])[] | select(.name == "serves") | .value | splits("\\s+") | select(length > 0)]
    | map(
        if test("^dispatch://" + $key + "/spec(@v[0-9]+)?#b-") then
          {address: ., block: "\($primary)#\(sub("^[^#]*#b-"; ""))"}
        elif test("^dispatch://" + $key + "/artifact/[^#@/]+(@v[0-9]+)?#b-") then
          {address: ., block: "\(capture("/artifact/(?<s>[^#@/]+)").s)#\(sub("^[^#]*#b-"; ""))"}
        elif test("^dispatch://requirement/") then
          {address: ., node: ("requirement/" + sub("^dispatch://requirement/"; ""))}
        else {address: ., other: true} end);
  [ $documents[] | worded | . as $doc | .blocks[]
    | .document = $doc.slug
    | .body = (.words | body)
    | .links = (.words | links)
    | .why = [.links[] | source]
    | .source = ([range(0; .links | length) as $i | select(.why[$i] == true) | .links[$i]] | first)
    | . as $b
    | $approval[$doc.id] as $v
    | .approved = (if $v == null then "none"
        elif ($v.tokens | has($b.id)) | not then "no"
        elif $v.tokens[$b.id] == $b.token then "yes"
        else "changed" end)
    | .approved_version = (if $v == null then "" else "v\($v.version)" end)
    | .node = ([$nodes[] | select(.kind == $b.type) | . as $n
        | select(((($n.text // "") | norm) == $b.body and $b.body != "")
            or any(addresses($doc; $b.id)[]; . as $a | any($n.informed_by[]; . == $a)))
        | "dispatch://\(.kind)/\(.id)"] | first)
    | if .node != null then .plan = "already" | .basis = "node \(.node)"
      elif .source != null then .plan = "converted" | .basis = "under \(.source)"
      elif .type == "requirement" then .plan = "redrawn"
        | .basis = (if (.links | length) == 0 then "its words cite no ask, comment or message of the issue"
            else "cites " + cited end)
      else . end ] as $blocks
  | ([$blocks[] | select(.type == "requirement") | {key: "\(.document)#\(.id)", value: .plan}]
      | from_entries) as $requirement
  | def carries:
      if .block != null then ($requirement[.block] == "converted" or $requirement[.block] == "already")
      elif .node != null then $node[.node] != null
      else false end;
    def told:
      .address + (if .block != null then " (\($requirement[.block] // "no block of the issue"))"
        elif .node != null then " (no node of the issue)"
        else " (another issue or kind)" end);
  $blocks[]
  | if .plan == null then
      served as $serves
      | ([$serves[] | select(carries) | .address] | first) as $via
      | if $via != null then .plan = "converted" | .basis = "serves \($via)"
        else .plan = "redrawn"
          | .basis = (if ($serves | length) == 0 then "serves no requirement"
              else "serves " + ([$serves[] | told] | join(", ")) end)
            + (if (.links | length) > 0 then "; cites " + cited else "" end)
        end
    else . end
  | ["block", $project, $key, .document, .id, .type, (if (.links | length) > 0 then "yes" else "no" end),
      .approved, .approved_version, .plan, .basis]
  | map(tostring | gsub("[\\t\\n\\r]"; " ")) | @tsv'

read_issue() {
  local documents typed cites primary
  read_documents || return 1
  jq -c 'select(.kind == "doc") | {id, slug, primary, approval, markdown,
    blocks: [.blocks[]? | select(.type == "requirement" or .type == "check")]} | select(.blocks | length > 0)' \
    "$dir/documents.jsonl" >"$dir/typed.jsonl" 2>"$dir/jq" || {
    why="the documents of $key hold no blocks to read: $(head -c 300 "$dir/jq")"
    return 1
  }
  documents="$(jq -n '[inputs | select(.kind == "doc")] | length' "$dir/documents.jsonl")" || return 1
  typed="$(jq -n '[inputs | .blocks[]] | length' "$dir/typed.jsonl")" || return 1
  [[ "$documents" =~ ^[0-9]+$ && "$typed" =~ ^[0-9]+$ ]] || {
    why="the documents of $key could not be counted"
    return 1
  }
  printf 'issue\t%s\t%s\t%s\t%s\t%s\n' "$project" "$key" "$status" "$documents" "$typed" >"$dir/issue.tsv"
  : >"$dir/rows.tsv"
  ((typed > 0)) || return 0
  primary="$(jq -rn 'first(inputs | select(.primary) | .slug) // "spec"' "$dir/documents.jsonl")" || return 1
  read_approved || return 1
  read_nodes || return 1
  : >"$dir/asks.jsonl"
  : >"$dir/comments.jsonl"
  : >"$dir/messages.jsonl"
  cites="$(jq -rn --arg key "$key" 'any(inputs; .markdown | test("dispatch://" + $key + "/(ask|comment|message)/"))' \
    "$dir/typed.jsonl")" || cites=''
  case "$cites" in
    true) read_conversation || return 1 ;;
    false) ;;
    *)
      why="the documents of $key could not be searched for addresses"
      return 1
      ;;
  esac
  jq -nr --arg key "$key" --arg project "$project" --arg primary "$primary" \
    --slurpfile documents "$dir/typed.jsonl" --slurpfile approved "$dir/approved.jsonl" \
    --slurpfile nodes "$dir/nodes.jsonl" --slurpfile asks "$dir/asks.jsonl" \
    --slurpfile comments "$dir/comments.jsonl" --slurpfile messages "$dir/messages.jsonl" \
    "$classify" >"$dir/rows.tsv" 2>"$dir/jq" || {
    why="the blocks of $key could not be classified: $(head -c 300 "$dir/jq" | tr '\t\n' '  ')"
    return 1
  }
  [[ "$(wc -l <"$dir/rows.tsv")" == "$typed" ]] || {
    why="$key holds $typed typed blocks, and $(wc -l <"$dir/rows.tsv") were classified"
    return 1
  }
}

issue_worker() {
  local index="$1" count="$2"
  key="$3" status="$4" project="${3%-*}" why=''
  dir="$work/issues/$key"
  mkdir -p "$dir"
  if read_issue; then
    printf 'read\n' >"$dir/state"
  else
    printf 'unknown\t%s\t%s\t%s\n' "$project" "$key" "${why:-its read stopped}" >"$dir/unknown.tsv"
  fi
  find "$dir" -type f ! -name '*.tsv' ! -name state -delete
  ((index % 250)) || printf 'read %d of %d open parent issues\n' "$index" "$count" >&2
}

if [[ "${1:-}" == --issue-worker ]]; then
  readonly work="$INVENTORY_WORK" base="$INVENTORY_BASE" socket="$INVENTORY_SOCKET"
  shift
  issue_worker "$@"
  exit 0
fi

base='' jobs=1 all_projects=0
projects=()
while (($#)); do
  case "$1" in
    --base) base="${2:-}" && shift 2 ;;
    --project) projects+=("${2:-}") && shift 2 ;;
    --all-projects) all_projects=1 && shift ;;
    --jobs) jobs="${2:-}" && shift 2 ;;
    -h | --help) usage && exit 0 ;;
    *) usage && cannot_measure "unknown argument: $1" ;;
  esac
done
[[ "$base" =~ ^https?://[^/]+ ]] || {
  usage
  cannot_measure "--base names no http or https address: ${base:-nothing}"
}
base="${base%/}"
readonly base
if ((all_projects == (${#projects[@]} > 0))); then
  usage
  cannot_measure "name the projects with --project, or read them all with --all-projects, and not both"
fi
for project in "${projects[@]}"; do
  [[ "$project" =~ ^[A-Z][A-Z0-9]*$ ]] || cannot_measure "--project $project is no project key"
done
[[ "$jobs" == 1 || "$jobs" == 2 ]] || cannot_measure "--jobs is $jobs: at most 2 reads run at once, so it takes 1 or 2"
readonly jobs all_projects projects
require_commands awk comm curl find jq sed sort tr uniq wc xargs

work_dir
trap 'rm -rf "$work"' EXIT
socket="${DISPATCH_PROXY_SOCKET:-}"
if [[ -n "$socket" ]]; then
  [[ -S "$socket" ]] || cannot_measure "DISPATCH_PROXY_SOCKET names $socket, which is no socket"
  # shellcheck disable=SC2031 # the caller's DISPATCH_URL: the address the proxy sends to
  [[ "${DISPATCH_URL:-}" == "$base" || "${DISPATCH_URL:-}" == "$base/" ]] ||
    cannot_measure "the proxy sends to DISPATCH_URL (${DISPATCH_URL:-unset}), not to --base $base: start it with DISPATCH_URL=$base"
  unset DISPATCH_TOKEN DISPATCH_TOKEN_FILE
else
  read_bearer
  (
    umask 077
    bearer >"$work/auth"
  )
fi
readonly socket

project_query=''
for project in "${projects[@]}"; do
  project_query+="&project=$(q "$project")"
done
readonly project_query

# The paged list is the inventory's; the unpaged list, read before and after it, is its control. An
# issue that stands open with no parent in both unpaged reads must be in the paged one, and each issue
# of the paged one must be in one of them; an issue that changed between the reads is counted apart.
unpaged_rows "$work/before.tsv"
paged_rows "$work/paged.tsv"
unpaged_rows "$work/after.tsv"
open_parents "$work/before.tsv" >"$work/before"
open_parents "$work/paged.tsv" >"$work/keys"
open_parents "$work/after.tsv" >"$work/after"
comm -12 "$work/before" "$work/after" | comm -23 - "$work/keys" >"$work/missing"
LC_ALL=C sort -u "$work/before" "$work/after" | comm -13 - "$work/keys" >"$work/extra"
moved="$(LC_ALL=C sort "$work/before" "$work/after" | uniq -u | wc -l)"
count="$(wc -l <"$work/keys")"
printf 'open issues with no parent: %d in the paged list; %d and %d in the unpaged list read before and after it (%d changed between those two reads)\n' \
  "$count" "$(wc -l <"$work/before")" "$(wc -l <"$work/after")" "$moved" >&2
if [[ -s "$work/missing" || -s "$work/extra" ]]; then
  printf 'UNKNOWN: in both unpaged reads and not in the paged list: %s\n' "$(tr '\n' ' ' <"$work/missing")" >&2
  printf 'UNKNOWN: in the paged list and in neither unpaged read: %s\n' "$(tr '\n' ' ' <"$work/extra")" >&2
  exit 2
fi
((count > 0)) || cannot_measure "UNKNOWN: the list holds no open issue with no parent in the projects named"

mkdir "$work/issues"
export INVENTORY_WORK="$work" INVENTORY_BASE="$base" INVENTORY_SOCKET="$socket"
awk -F'\t' 'NR == FNR { open[$1] = 1; next } ($1 in open) && !seen[$1]++ { print $1 "\t" $2 }' \
  "$work/keys" "$work/paged.tsv" | LC_ALL=C sort -t- -k1,1 -k2,2n |
  awk -v count="$count" '{ print NR, count, $1, $2 }' |
  xargs -P "$jobs" -L 1 bash "$script" --issue-worker ||
  printf 'a reader of the issues ended with a failure: each issue it did not finish reads UNKNOWN\n' >&2

: >"$work/out.tsv"
while read -r key; do
  dir="$work/issues/$key"
  if [[ -f "$dir/state" ]]; then
    cat "$dir/rows.tsv" "$dir/issue.tsv" >>"$work/out.tsv"
  elif [[ -f "$dir/unknown.tsv" ]]; then
    cat "$dir/unknown.tsv" >>"$work/out.tsv"
  else
    printf 'unknown\t%s\t%s\tits reader ended with no answer\n' "${key%-*}" "$key" >>"$work/out.tsv"
  fi
done < <(LC_ALL=C sort -t- -k1,1 -k2,2n "$work/keys")

cat "$work/out.tsv"
awk -F'\t' -v OFS='\t' '
  $1 == "issue" { open[$2]++; if ($6 > 0) held[$2]++ }
  $1 == "unknown" { open[$2]++; unknown[$2]++ }
  $1 == "block" { blocks[$2]++; plan[$2, $10]++ }
  END {
    for (p in open) print "project", p, open[p], held[p] + 0, blocks[p] + 0, plan[p, "converted"] + 0,
      plan[p, "redrawn"] + 0, plan[p, "already"] + 0, unknown[p] + 0
  }' "$work/out.tsv" | LC_ALL=C sort

read -r issues held blocks converted redrawn already unknown < <(awk -F'\t' '
  $1 == "issue" { issues++; if ($6 > 0) held++ }
  $1 == "unknown" { issues++; unknown++ }
  $1 == "block" { blocks++; plan[$10]++ }
  END { print issues + 0, held + 0, blocks + 0, plan["converted"] + 0, plan["redrawn"] + 0, plan["already"] + 0, unknown + 0 }' \
  "$work/out.tsv")
printf 'open parent issues: %d, of which %d hold requirement or check blocks and %d could not be read\n' \
  "$issues" "$held" "$unknown" >&2
printf 'blocks: %d; converted %d, redrawn %d, already %d\n' "$blocks" "$converted" "$redrawn" "$already" >&2
((issues == count)) || cannot_measure "UNKNOWN: the inventory answered $issues issues of the $count it listed"
if ((unknown > 0)); then
  awk -F'\t' '$1 == "unknown" { printf "UNKNOWN: %s: %s\n", $3, $4 }' "$work/out.tsv" >&2
  exit 2
fi
((blocks > 0)) || cannot_measure "UNKNOWN: the $issues open parent issues hold no requirement or check block"
if ((converted > 0)); then
  awk -F'\t' '$1 == "block" && $10 == "converted" {
    printf "FAIL: %s %s#%s, a %s, is no node yet: %s\n", $3, $4, $5, $6, $11 }' "$work/out.tsv" >&2
  exit 1
fi
printf "PASS: each of the %d blocks is a node already or goes back to its issue's owner\n" "$blocks" >&2
