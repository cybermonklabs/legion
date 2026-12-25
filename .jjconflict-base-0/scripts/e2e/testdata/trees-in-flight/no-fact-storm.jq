# A no-fact storm: the GitHub consumer applied nothing in any line of hour 10 of the window while its
# prefixLagSeconds stays 0 (the audit's planted day, whose samples pass the consumer-lag reading).
include "day"; day | to_entries | map(.key as $n | .value | if $n >= 600 and $n < 660 then .jsonPayload.consumers["legion-go-ACME-github"].applied = 0 else . end)
