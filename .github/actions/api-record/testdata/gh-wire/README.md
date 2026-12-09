# gh's bytes on `http_unix_socket`

These are bytes captured on 2026-12-06 from plain gh 2.98.0 (2026-08-20), not Legion's `gh` wrapper.
A local `node:net` Unix-socket server wrote each connection's input before replying with a synthetic HTTP/1.1 answer.
The environment was empty except `PATH=/usr/bin:/bin`, a scratch `HOME`, `GH_CONFIG_DIR`, `GH_TOKEN` set to the synthetic value of `.github/actions/api-record/test/gh.test.cjs#TOKEN`, `GH_NO_UPDATE_NOTIFIER=1`, `GH_TELEMETRY=false` and `GH_PROMPT_DISABLED=1`.
The config held `http_unix_socket: "<scratch>/s.sock"`.
No request reached GitHub and the token was synthetic from the start.
Each committed file differs from its capture in one header value alone: gh sent `Authorization: token` followed by that synthetic value, and the file holds the placeholder `<GH_TOKEN>` in the value's place.
`test/gh.test.cjs` puts the synthetic value back before it replays a file, so the bytes it sends are the bytes gh sent.
Content-Length and chunk sizes count body bytes alone, so the placeholder changes no framing: CRLF, chunk framing and body bytes are as captured.

| Fixture | Command (plain gh) |
| --- | --- |
| `rest-get.http` | `gh api repos/o/r/pulls/1` |
| `post-body.http` | `gh api -X POST repos/o/r/issues -f title=t` |
| `graphql.http` | `gh api graphql -f query='query{rateLimit{cost}}'` |
| `redirect.http` | `gh api repos/o/r/moved`, answered with `301 Location: https://api.github.com/repos/o/r/pulls/1` |
| `redirect-hop.http` | The following request from the same command and redirect answer. |
| `upload.http` | `gh api -X POST 'https://uploads.github.com/repos/o/r/releases/1/assets?name=asset.bin' -H 'Content-Type: application/octet-stream' --input asset.bin`, where the file held `abc` |
| `chunked-input.http` | `printf x \| gh api -X PATCH repos/o/r/pulls/1 --input -` |

`test/gh.test.cjs` replays these bytes through the final forwarder, including chunked stdin and the uploads host.
The runner's gh is tested live against the local HTTP stand-in by `.github/scripts/api-record-gh.test.sh`; these captures do not claim to be from that runner version.
