# curl's bytes on the recorder's Unix socket

This directory has no runner capture.
The runner's curl wire bytes must be captured from the requests that `bash .github/scripts/api-record-curl.test.sh` sends through `gh_read_curl`, using `curl --unix-socket <socket> http://api.github.com/<path>`.
The required shapes are a GET with Authorization, a retry under `--retry-all-errors`, an unfollowed artifact archive 302 and a request to a non-API host.
Each captured file must state its command, run and curl version in a header, and replace only the Authorization value with a placeholder.
A local curl capture or hand-written bytes cannot establish what the runner sent.
