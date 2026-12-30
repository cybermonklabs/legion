# The GitHub consumer's lastHandledAt flat for the whole hour 7, as in flat-github-hour, and the sample
# of minute 450, inside hour 7, half-written: the hour FAIL says that an unparsed line may fill it.
include "samples"; day | to_entries | map(.key as $n | .value | if $n >= 420 and $n < 480 then .consumers[1].lastHandledAt = handled(419) else . end) |
  .[450] |= (tojson | .[0:80])
