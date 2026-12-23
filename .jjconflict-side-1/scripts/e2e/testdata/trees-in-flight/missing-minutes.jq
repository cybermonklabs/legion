# 1,440 lines in which 100 minutes appear twice and 100 are missing: 1,340 distinct minutes. The
# missing minutes are spread 14 apart, so every hour keeps lines that apply.
include "day"; [range(0; 100) | . * 14 + 7] as $gone | [range(0; 1440) | select(. as $m | $gone | index($m) | not) | line(.)] + [range(0; 100) | line(. * 14)] | sort_by(.jsonPayload.minute)
