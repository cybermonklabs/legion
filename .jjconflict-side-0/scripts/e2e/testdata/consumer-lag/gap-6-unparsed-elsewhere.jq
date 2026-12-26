# The run rule's six unreadable samples from minute 700, and one half-written line far from them, the
# sample of minute 1000: the run FAIL names no unparsed line, since none can fall in that run.
include "samples"; day | to_entries | map(if .key >= 700 and .key < 706 then {at: .value.at, error: "legion state: connection refused"} elif .key == 1000 then .value | tojson | .[0:80] else .value end)
