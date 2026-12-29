# The same half-written line 701, with the GitHub consumer 900 s behind in the samples of minutes 800
# to 859: a FAIL of the daemon among the lines that parse outranks the instrument's UNKNOWN.
include "samples"; day | .[700] |= (tojson | .[0:80]) |
  to_entries | map(.key as $n | .value | if $n >= 800 and $n < 860 then .consumers[1].waiting = 3000 | .consumers[1].oldestAgeSeconds = 900 else . end)
