# INFRA-8446 round 4's Go Job at the final head, without the control series: the module's build, each
# row's test, W1's table and row 132's callers at -race -count=20, the webhook CI lane's two marker
# tests under -race, the listener's whole race run but EVENT_STORE, the serverchange run, the bus's
# and the outbox's whole race runs and the daemon's two 413 tests. summary.tsv holds a line per
# command.
STORE_PREFIX=go
head=@FINAL_HEAD@
envoy=$PWD/packages/envoy
daemon=$PWD/packages/daemon
gvisor=$TMPDIR/i8446-gvisor-skips.txt
gv=(@GVISOR_SKIPS@)
rows=(@ROW_TESTS@)
group1=(@CALLERS_GROUP1@)
listener=(@CALLERS_LISTENER@)
docker_listed=(@CALLERS_DOCKER@)
printf '%s\n' "${gv[@]}" | sed '/^$/d' | sort -u >"$gvisor"
begin "$head"

step "go build ./... (packages/envoy)" go-build "$envoy" none go build ./...

for t in "${rows[@]}"; do
	step "race count=20 $t" "race-$t" "$envoy" 20 \
		env CGO_ENABLED=1 go test -race -count=20 -timeout 60m -v -run "^$t\$" ./cmd/listener/
done

step "race count=20 W1 table TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext" race-w1-table "$envoy" 20 \
	env CGO_ENABLED=1 go test -race -count=20 -timeout 60m -v -run '^TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext$' ./internal/bus/

step "race webhook CI lane marker tests" race-webhook-marker "$envoy" 2 \
	env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v -run '^(TestABodyPastTheHubsMaxPayloadIsStoredAsOneMarker|TestTheMarkerThresholdIsTheConnectedHubsMaxPayload)$' ./internal/webhook/

# EVENT_STORE's tests start the event store's containers through Docker, which a builds Job lacks;
# their own target, event_store_containers_test, runs them in CI, and this Job skips them by name.
build=$envoy/cmd/listener/BUILD.bazel
es=''
es_ok=0
if grep -q '^EVENT_STORE = \[' "$build"; then
	es_ok=1
	es=$(names_in "$build" EVENT_STORE)
else
	miss "cmd/listener EVENT_STORE" missing "the head's cmd/listener/BUILD.bazel holds no EVENT_STORE list, so the tests that need Docker are unknown; the whole listener run does not run"
fi
es_lines=$(tr '|' '\n' <<<"$es" | sed '/^$/d' | sort -u)
callers_all=$(printf '%s\n' "${group1[@]}" "${listener[@]}" "${docker_listed[@]}" | sed '/^$/d' | sort -u)
callers_in_es=$(comm -12 <(printf '%s\n' "$callers_all") <(printf '%s\n' "$es_lines") | sed '/^$/d')
docker_sorted=$(printf '%s\n' "${docker_listed[@]}" | sed '/^$/d' | sort -u)
{
	echo "cmd/listener EVENT_STORE at $head, each skipped in the whole listener run (Docker):"
	if [ -n "$es_lines" ]; then sed 's/^/  skipped: /' <<<"$es_lines"; else echo "  none"; fi
	echo "row 132 callers among them, not run in this Job:"
	if [ -n "$callers_in_es" ]; then sed 's/^/  caller skipped: /' <<<"$callers_in_es"; else echo "  none"; fi
} | tee "$art/logs/listener-event-store.txt"
store "$art/logs/listener-event-store.txt"
if [ "$es_ok" = 1 ] && [ "$callers_in_es" != "$docker_sorted" ]; then
	miss "row 132 callers in EVENT_STORE" inventory "the inventory's callers-docker.txt names '$(paste -sd ' ' <<<"$docker_sorted")', the head's EVENT_STORE holds the callers '$(paste -sd ' ' <<<"$callers_in_es")'"
fi

# The skip's small case, on the race binary the whole run then takes from the build cache: -test.list
# shows each name is a test, and a -run of the names under a -skip of the same names runs nothing.
if [ "$es_ok" = 1 ] && [ -n "$es" ]; then
	log=$art/logs/event-store-list.log
	start=$SECONDS
	{
		printf 'i8446: in %s: go test -race -count=1 -list %q ./cmd/listener/\n' "$envoy" "^($es)\$"
		(cd "$envoy" && env CGO_ENABLED=1 go test -race -count=1 -list "^($es)\$" ./cmd/listener/)
	} >"$log" 2>&1
	code=$?
	store "$log"
	listed=$(grep -E '^Test[A-Za-z0-9_]*$' "$log" | sort -u)
	if [ "$code" = 0 ] && [ "$listed" = "$es_lines" ]; then
		record "EVENT_STORE -list" "$code" "$((SECONDS - start))" "each name is a test: $(paste -sd ' ' <<<"$listed")"
	else
		misses=$((misses + 1))
		record "EVENT_STORE -list" "$code" "$((SECONDS - start))" "listed '$(paste -sd ' ' <<<"$listed")', want '$(paste -sd ' ' <<<"$es_lines")'"
	fi
	log=$art/logs/event-store-skip.log
	start=$SECONDS
	{
		printf 'i8446: in %s: go test -race -count=1 -v -run %q -skip %q ./cmd/listener/\n' "$envoy" "^($es)\$" "^($es)\$"
		(cd "$envoy" && env CGO_ENABLED=1 go test -race -count=1 -v -run "^($es)\$" -skip "^($es)\$" ./cmd/listener/)
	} >"$log" 2>&1
	code=$?
	store "$log"
	if [ "$code" = 0 ] && grep -q 'testing: warning: no tests to run' "$log" && ! grep -q '^=== RUN' "$log"; then
		record "EVENT_STORE -run under -skip" "$code" "$((SECONDS - start))" "no tests to run, no === RUN line"
	else
		misses=$((misses + 1))
		record "EVENT_STORE -run under -skip" "$code" "$((SECONDS - start))" "want exit 0, 'testing: warning: no tests to run' and no === RUN line; === RUN lines: $(grep -c '^=== RUN' "$log")"
	fi
fi

run_callers=$(printf '%s\n' "${group1[@]}" "${listener[@]}" | sed '/^$/d' | sort -u | comm -23 - <(printf '%s\n' "$es_lines"))
n_run=$(grep -c . <<<"$run_callers")
if [ "$n_run" = 0 ]; then
	miss "race count=20 row 132 callers" none "no caller outside EVENT_STORE to run"
else
	step "race count=20 row 132 callers (${#group1[@]} listed for listener_group1_test, ${#listener[@]} for listener_test, $n_run run)" race-row132-callers "$envoy" \
		$((n_run * 20)) env CGO_ENABLED=1 go test -race -count=20 -timeout 240m -v -run "^($(paste -sd '|' <<<"$run_callers"))\$" ./cmd/listener/
fi

if [ "$es_ok" = 1 ] && [ -n "$es" ]; then
	step "race ./cmd/listener/ whole but EVENT_STORE" race-listener-whole "$envoy" any \
		env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v -skip "^($es)\$" ./cmd/listener/
	ran=$(grep -aE "^=== RUN   ($es)(/|\$)|--- (PASS|FAIL|SKIP): ($es) " "$art/logs/race-listener-whole.log" | sort -u | paste -sd ' ')
	[ -z "$ran" ] || miss "EVENT_STORE in the whole listener run" ran "-skip did not hold: $ran"
elif [ "$es_ok" = 1 ]; then
	step "race ./cmd/listener/ whole (EVENT_STORE is empty)" race-listener-whole "$envoy" any \
		env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v ./cmd/listener/
fi

step "serverchange TestServerChange" serverchange "$envoy" 1 \
	go test -count=1 -timeout 60m -v -tags serverchange -run '^TestServerChange$' ./cmd/listener/

step "race ./internal/bus/ whole" race-bus-whole "$envoy" any \
	env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v ./internal/bus/

# The ALONE tests, whose bounds are on time, run by themselves with -parallel=1 after the rest of
# the package, as the package's BUILD.bazel splits it.
alone=$(names_in "$envoy/internal/dispatch/outbox/BUILD.bazel" ALONE)
if [ -z "$alone" ]; then
	miss "outbox ALONE" missing "the head's internal/dispatch/outbox/BUILD.bazel gives no ALONE names; neither outbox run runs"
else
	n_alone=$(tr '|' '\n' <<<"$alone" | grep -c .)
	echo "outbox ALONE ($n_alone): $alone" | tee "$art/logs/outbox-alone.txt"
	store "$art/logs/outbox-alone.txt"
	step "race ./internal/dispatch/outbox/ whole but ALONE" race-outbox-rest "$envoy" any \
		env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v -skip "^($alone)\$" ./internal/dispatch/outbox/
	step "race ./internal/dispatch/outbox/ ALONE -parallel=1" race-outbox-alone "$envoy" "$n_alone" \
		env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v -parallel=1 -run "^($alone)\$" ./internal/dispatch/outbox/
fi

step "daemon 413 contract tests" daemon-413 "$daemon" 2 \
	go test -count=1 -timeout 60m -v -run '^(TestOutboxRoleMessageTheListenerRefusesForItsSizeEnds|TestHTTPPublisherTellsARefusalOfTheMessageItselfApart)$' ./internal/daemon/ ./internal/notify/

verdict
