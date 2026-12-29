# The GitHub consumer's lastHandledAt stays at one value for 60 minutes from minute 450, across
# hours 7 and 8: neither whole hour is silent, so the hour rule passes it.
include "samples"; day | to_entries | map(.key as $n | .value | if $n >= 450 and $n < 510 then .consumers[1].lastHandledAt = handled(449) else . end)
