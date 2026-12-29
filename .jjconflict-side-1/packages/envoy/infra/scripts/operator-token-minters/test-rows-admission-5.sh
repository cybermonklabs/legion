# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

pin_one_cpu() {
  local lines line cpus="" cpu
  command -v taskset >/dev/null || fail "$1: taskset is missing, so the item cannot pin review's calls to one CPU"
  mapfile -t lines </proc/self/status
  for line in "${lines[@]}"; do
    [[ "$line" != Cpus_allowed_list:$'\t'* ]] || cpus="${line#*$'\t'}"
  done
  [ -n "$cpus" ] || fail "$1: /proc/self/status holds no Cpus_allowed_list line, so the item cannot pin review's calls to one CPU"
  cpu="$(cpus_first "$cpus")"
  taskset -cp "$cpu" "$BASHPID" >/dev/null || fail "$1: taskset could not pin the item to CPU $cpu of $cpus"
  : >"$world/clusters/operator-cluster/review-record-cpus"
}
want_one_cpu_calls() {
  local call cpus wrong="" recorded=0
  for call in "$world/clusters/operator-cluster"/review-call-*.json; do
    [ -e "$call" ] || continue
    recorded=$((recorded + 1))
    call="${call%.json}"
    if [ ! -e "$call.cpus" ]; then
      wrong+="; ${call##*/} wrote no list of its CPUs"
      continue
    fi
    cpus=""
    read -r cpus <"$call.cpus" || true
    cpus_one "$cpus" || wrong+="; ${call##*/} ran with CPUs ${cpus:-none} allowed"
  done
  [ "$recorded" -gt 0 ] || fail "$1: the fake recorded no review call on operator-cluster, so no call was held to one CPU"
  [ -z "$wrong" ] || fail "$1: a review call was not held to one CPU: ${wrong#; }"
}

review_answer_row() {
  local dir="$world/clusters/operator-cluster" chain
  base_world
  case "$1" in
    judged | chunked | repeated | witness-copied)
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" envoy-operator ""
      ;;
    follow-refused | follow-nostatus)
      subject_grant operator-cluster "$(sa_subject kube-system generic-garbage-collector)" create "" serviceaccounts token envoy-operator envoy-operator
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" kube-system ""
      ;;
  esac
  case "$1" in
    repeated) : >"$dir/review-repeated" ;;
    witness-copied) : >"$dir/review-witness-copied" ;;
    follow-refused) : >"$dir/review-follow-refused" ;;
    follow-nostatus) : >"$dir/review-follow-nostatus" ;;
  esac
  if [ "$1" = chunked ]; then
    pin_one_cpu "two or more reviews answered as separate documents ($1)"
    REVIEW_WORKERS=4 run
    want_one_cpu_calls "two or more reviews answered as separate documents ($1)"
  else
    run
  fi
  case "$1" in
    judged | chunked)
      want_status 1 "two or more reviews answered as separate documents ($1)"
      want_line "FINDING system:serviceaccount:legion:worker: create pods in envoy-operator" \
        "two or more reviews answered as separate documents ($1)"
      ! has_prefix "UNKNOWN live: RBAC on operator-cluster: the API server's answer to the reviews" ||
        fail "two or more reviews answered as separate documents ($1): the answer could not be read"
      ;;
    repeated | witness-copied)
      want_rbac_unknown "the API server answered " "an answer that repeats one review and leaves out another ($1)"
      want_text " of the " "an answer that repeats one review and leaves out another ($1)"
      want_text " reviews asked, in " "an answer that repeats one review and leaves out another ($1)"
      ;;
    follow-refused | follow-nostatus)
      chain="create pods in kube-system, so it can become system:serviceaccount:kube-system:generic-garbage-collector"
      if [ "$1" = follow-refused ]; then
        want_rbac_unknown "the witness review, the cluster-admin binding's group system:masters, was not allowed, so a refusal from this API server proves nothing" \
          "a follow round answered $1, where the seeded chain would go unseen"
      else
        want_rbac_unknown "the API server's answer to the reviews could not be read: " \
          "a follow round answered $1, where the seeded chain would go unseen"
        want_text "is not a SubjectAccessReview with a status" "a follow round answered $1"
      fi
      ! has_prefix "FINDING system:serviceaccount:legion:worker: $chain" ||
        fail "a follow round answered $1: the chain was still found, so the item plants nothing"
      ;;
  esac
}
if matrix cy; then
  each review_answer_row judged chunked repeated witness-copied follow-refused follow-nostatus
  passed "(cy) reviews answered as one document each are judged, asked in one call or in four at once; an answer that repeats one and leaves out another reads UNKNOWN naming the count; and a follow round whose answer is all refused or has no status reads UNKNOWN for its witness"
fi

worker_cap_row() {
  local dir="$world/clusters/operator-cluster" calls want later file
  base_world
  [ "$1" = bad-workers ] || pin_one_cpu "the review calls of item $1"
  case "$1" in
    capped) echo 2 >"$dir/global-default-seats"; want=2 ;;
    upper) echo 40 >"$dir/global-default-seats"; want=4 ;;
    refused) : >"$dir/metrics-refused"; want=1 ;;
    no-seats) : >"$dir/metrics-without-seats"; want=1 ;;
    bad-workers)
      REVIEW_WORKERS=abc run
      want_rbac_unknown "REVIEW_WORKERS is not a whole number from 1 to 9999, so the reviews were not asked" \
        "a REVIEW_WORKERS that is no number"
      return
      ;;
    later-refused | later-short)
      REVIEW_WORKERS=4 run
      want_one_cpu_calls "the first run of $1"
      for file in "$dir"/review-requests-*.tsv; do
        if ! grep -qxF group:system:masters < <(cut -f7 "$file"); then later="$(cut -f7 "$file" | sed -n 1p)"; break; fi
      done
      [ -n "$later" ] || fail "no batch of the first run went without the witness, so the item ($1) proves nothing"
      rm -f "$dir"/review-call-*.json "$dir"/review-call-*.cpus "$dir"/review-requests-*.tsv "$dir/review-calls"
      if [ "$1" = later-refused ]; then
        printf '%s\n' "$later" >"$dir/review-refuse-holding"
        want="the API server refused the review (it needs create on subjectaccessreviews"
      else
        printf '%s\n' "$later" >"$dir/review-short-holding"
        want="the API server answered "
      fi
      REVIEW_WORKERS=4 run
      want_one_cpu_calls "the second run of $1"
      want_rbac_unknown "$want" "the batch holding $later alone, of four, $1"
      return
      ;;
  esac
  REVIEW_WORKERS=4 run
  want_one_cpu_calls "a clean world asked in capped calls ($1)"
  want_status 0 "a clean world asked in capped calls ($1)"
  want_text "PASS live: RBAC on operator-cluster: " "a clean world asked in capped calls ($1)"
  calls=$(find "$dir" -maxdepth 1 -name 'review-call-*.json' | wc -l)
  [ "$calls" -eq "$want" ] ||
    fail "the review on operator-cluster ($1) was asked in $calls kubectl calls, want $want"
}
if matrix cz; then
  each worker_cap_row capped upper refused no-seats bad-workers later-refused later-short
  passed "(cz) review's calls on a cluster are REVIEW_WORKERS capped at the API server's global-default seats (2 seats: 2 calls of 4; 40 seats: 4), one call when the seats cannot be read, UNKNOWN for a REVIEW_WORKERS that is no number, and UNKNOWN when one later batch alone is refused or answers short"
fi

if row de; then
  de_wrong=()
  while read -r de_list de_first de_one; do
    de_got="$(cpus_first "$de_list")"
    [ "$de_got" = "$de_first" ] || de_wrong+=("cpus_first read the first CPU of $de_list as $de_got, want $de_first")
    if cpus_one "$de_list"; then de_got="one CPU"; else de_got="more than one CPU"; fi
    [ "$de_got" = "$de_one" ] || de_wrong+=("cpus_one read $de_list as $de_got, want $de_one")
  done <<'LISTS'
0-31 0 more than one CPU
3 3 one CPU
0,2-3 0 more than one CPU
1,5,7-9 1 more than one CPU
0,2 0 more than one CPU
2,5 2 more than one CPU
2-3,5 2 more than one CPU
1-2,4-5 1 more than one CPU
LISTS
  [ "${#de_wrong[@]}" -eq 0 ] || { printf -v de_text '%s; ' "${de_wrong[@]}"; fail "the CPU lists Linux printed were misread: ${de_text%; }"; }
  passed "(de) the first CPU of a Cpus_allowed_list and whether it is one CPU are read from eight lists Linux printed"
fi
