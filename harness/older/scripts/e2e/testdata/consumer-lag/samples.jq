# The time 20 s into minute $i of 2026-01-01 (UTC), where the daemon last handled a message of each
# consumer, so every consumer's lastHandledAt advances in every hour.
def handled($i): 1767225600 + $i * 60 + 20 | strftime("%Y-%m-%dT%H:%M:%SZ");

# One sample of scripts/e2e/consumer-lag-sample.sh, 30 s into minute $i of 2026-01-01 (UTC): project
# ACME's daemon booted at the day's start, its third boot, and its three consumers are caught up,
# each having handled a message 10 s before, and none has an open give-up.
def sample($i): {
  at: (1767225600 + $i * 60 + 30 | strftime("%Y-%m-%dT%H:%M:%SZ")),
  project: "ACME",
  startedAt: "2026-01-01T00:00:00Z",
  boots: 3,
  consumers: [
    {name: "legion-go-ACME-dispatch", waiting: 0, oldestAgeSeconds: null, lastHandledAt: handled($i), stalled: false, unavailable: null},
    {name: "legion-go-ACME-github", waiting: 0, oldestAgeSeconds: null, lastHandledAt: handled($i), stalled: false, unavailable: null},
    {name: "legion-go-ACME-wake", waiting: 0, oldestAgeSeconds: null, lastHandledAt: handled($i), stalled: false, unavailable: null}
  ],
  intakeGiveUps: []
};

# Every sample of that day, oldest first.
def day: [range(0; 1440) | sample(.)];

# $n minutes spread over the day, 23 apart from minute 0, so no two are adjacent and no run of
# them is longer than a minute.
def spread($n): [range(0; $n) | . * 23];

# The day with $n spread samples made samples that do not count, in turn: the GitHub consumer
# reads unavailable, its oldestAgeSeconds is null while 5 messages wait, or the sampler could not
# read the state at all.
def uncounted($n): spread($n) as $at | day | to_entries | map(
  (.key as $k | $at | index($k)) as $i |
  if $i == null then .value
  elif $i % 3 == 0 then .value | .consumers[1].unavailable = "read the consumer's info: context deadline exceeded"
  elif $i % 3 == 1 then .value | .consumers[1].waiting = 5 | .consumers[1].oldestAgeSeconds = null
  else {at: .value.at, error: "legion state: connection refused"} end);

# The unavailable text of a consumer or stream NATS does not find, as nats.go's APIError prints it.
def not_found($code; $what): "read the consumer's info: nats: API error: code=404 err_code=\($code) description=\($what) not found";

# The day with the GitHub consumer's open give-ups at the count open gives for each minute (its input
# is the minute), where the sample lists the consumer only when the count is above 0, as the state
# does.
def github_give_ups(open): day | to_entries | map(.key as $n | .value |
  ($n | open) as $count | if $count > 0 then .intakeGiveUps = [{name: "legion-go-ACME-github", open: $count}] else . end);

# How many of the minutes in steps are at or before minute $n: a count of one give-up at each step.
def steps_by($n; steps): [steps[] | select(. <= $n)] | length;
