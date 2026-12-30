# 1,440 samples in which 100 minutes appear twice and 100 are missing: 1,340 minutes. The missing
# minutes are spread 14 apart, so no run of them is longer than a minute.
include "samples"; [range(0; 100) | . * 14 + 7] as $gone | [range(0; 1440) | select(. as $m | $gone | index($m) | not) | sample(.)] + [range(0; 100) | sample(. * 14)] | sort_by(.at)
