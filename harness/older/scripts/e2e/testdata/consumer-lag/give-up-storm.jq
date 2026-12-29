# A give-up storm: from minute 600 the GitHub consumer's open give-ups rise by 210 a minute for an
# hour, while its lastHandledAt advances, nothing waits and every age is null (a consumer that
# decodes no envelope gives each one up and terminates it, which counts as handled).
include "samples"; github_give_ups(if . < 600 then 0 elif . < 660 then (. - 599) * 210 else 12600 end)
