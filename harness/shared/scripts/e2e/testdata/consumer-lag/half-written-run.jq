# Six half-written lines in a row, the samples of minutes 700 to 705, everything else healthy: the run
# rule fails, and the verdict says that unparsed lines may fill those minutes.
include "samples"; day | to_entries | map(if .key >= 700 and .key < 706 then .value | tojson | .[0:80] else .value end)
