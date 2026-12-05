| Action (pin) | Fetch | Attempts and waits | Retried | A 404 or 403 | Source at the pin |
| --- | --- | --- | --- | --- | --- |
| `actions/checkout` v7.0.1 `3d3c42e5` | `git fetch`, `ls-remote`, `lfs fetch`; the REST tarball when git is missing | 3, random 10-20 s | any failure | retried like any other | `src/retry-helper.ts:3-5,25-51`; `src/git-command-manager.ts:315-317`; `src/github-api-helper.ts:35-38,177-195` |
| `actions/cache/restore` v6.1.0 `55cc8345` | lookup (cache service v2) | 5, 3 s then random 4.5-15.2 s | 500, 502, 503, 504; a connection error ends at once as a miss | not retried | `dist/restore-only/index.js:92691-92834` |
| | download (Azure SDK) | 4 tries per request, 0, 4, 12 s | 500, 503 and network errors | not retried | `:64368-64509`, `:91611-91757` |
| `actions/download-artifact` v8.0.1 `3e5f45b2` | artifact list (Twirp) | 5, as the cache lookup | 500, 502, 503, 504, 429 | not retried | `dist/index.js:81859-81984` |
| | blob download | 5, fixed 5 s | any error, 30 s idle | retried | `:125120-125186` |
| `actions/setup-go` v7.0.0 `b7ad1dad` | Go archive (`@actions/tool-cache` `downloadTool`) | 3, random 10-20 s | 5xx, 408, 429, network errors | not retried | `dist/setup/index.js:41852-41976` |
| `actions/setup-node` v7.0.0 `82076278` | Node archive (`downloadTool`) | 3, random 10-20 s | as setup-go | not retried | `src/distributions/base-distribution.ts:138-161` |
| `oven-sh/setup-bun` v2.2.0 `0c5077e5` | binary (`downloadTool`) | 3, random 10-20 s | as setup-go | not retried | `src/action.ts:182`; `dist/setup/index.js:116` |
| `docker/setup-buildx-action` v4.4.1 `f87e5991` | releases JSON; binary (`downloadTool`) | 3 (1 s, 3 s); 3, random 10-20 s | 408, 429, 5xx, network errors | not retried | `dist/index.cjs:119,162` |
| `github/codeql-action/init` v4.39.3 `33d7b85d` | CodeQL bundle | 1 streamed attempt, then 3 `downloadTool` attempts, random 10-20 s | as setup-go | 404 thrown; 403 falls back once | `src/tools-download.ts:36,62-122`; `src/setup-codeql.ts:967-1019` |

None of these bounds its whole retry chain; each step that uses one gets its limit here (R2).
