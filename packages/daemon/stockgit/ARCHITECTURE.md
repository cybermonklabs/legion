# stockgit

`github.com/cybermonklabs/legion/packages/daemon/stockgit` is a public Go module of one package, which reads a repository from a stock git server: a server that serves git over HTTPS and admits a reader whose GitHub token may read the repository, such as GitHub or the server a deployment names in `git_base_url`.
It imports the standard library alone, so a module that requires it requires nothing else with it.

Legion's daemon fetches a repository's notes from its git origin through it (`workspace.NewOriginTips` in `packages/daemon/internal/workspace`), when a workspace read leaves out the commits that origin holds.

## What it holds

- `Remote`: one repository on a git server, its `https://HOST[:PORT][/PATH]/<owner>/<name>` address, the GitHub token the server checks, and the CA its certificate chains to.

- `Remote.Env`: a git environment that sends the token as HTTP Basic auth of `x-access-token`, follows no redirect, and trusts the server's CA, each for the remote's URL alone, as `GIT_CONFIG_KEY_<n>`/`GIT_CONFIG_VALUE_<n>` pairs after the caller's own, so the token is in no argv and no configuration file, and a redirect cannot carry it to another host.

- `Remote.FetchArgs` and `Remote.Fetch`: a `git fetch` from that URL.

Its tests run a real `git http-backend` behind a server that admits HTTP Basic auth of `x-access-token` alone, with a control for each claim: a Bearer token is refused, a credential and CA scoped to every URL reach another repository, the token is found in argv or a file where a control puts it, and a redirect git is let follow carries the token to the host it names.
