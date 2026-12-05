# c-setup-retry negative controls, run in the pod on 2026-12-05 against setup-fetch-stand-in.py
- 6fe28d84's install-omp curl (`curl -fsSL --retry 3 --retry-all-errors --max-time 300`, its action.yml line 48) against a route that answers 500 for 60 s: exit 22 after 7.0 s, 4 requests (job 142980760594 failed the same way).
- The same against a 404: exit 22, 4 requests.
- c49a397a's ci_tools_curl curl (`curl -fsSL --retry 7 --retry-all-errors --retry-max-time 60 --max-time "$max_time"`, ci-tools.sh line 634, max_time 60) against a 404: exit 22, 7 requests.
