# The no-fact storm of hour 10, while another project's legion-go-OTHER-github group applies in every
# line: it must not fill ACME's hour, with the consumers named or not.
include "day"; day | to_entries | map(.key as $n | .value | .jsonPayload.consumers["legion-go-OTHER-github"] = {prefixLagSeconds: 0, applied: 1} |
  if $n >= 600 and $n < 660 then .jsonPayload.consumers["legion-go-ACME-github"].applied = 0 else . end)
