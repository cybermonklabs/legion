# Six samples in a row from minute 700 the sampler could not read: no counted sample for 6
# minutes inside hour 11, which still has samples whose lastHandledAt advances (the run rule's own
# control).
include "samples"; day | to_entries | map(if .key >= 700 and .key < 706 then {at: .value.at, error: "legion state: connection refused"} else .value end)
