# stockgit

`github.com/cybermonklabs/legion/packages/daemon/stockgit` is a public Go package, which reads a repository from a stock git server: the git cache of INFRA-4651, which serves git over HTTPS and admits a reader whose GitHub token may read the repository.
It imports the standard library alone, so a program that imports it links nothing else of this repository.
It is no module of its own: a module that uses it requires `github.com/cybermonklabs/legion`, and the requirements of that module's go.mod take part in the version selection.
Go refuses to download a module as large as this repository, so the version it requires is a commit that `scripts/go-module-commit.sh make <branch> packages/daemon/stockgit` writes.

Legion's `workspace-init provision --virtual` (`packages/daemon/internal/workspace`, `cmd/legion`) reads the git cache through it.
lattice's `vwsd` reads the same cache with stock git and the same credential: the pod's GitHub lease as HTTP Basic auth of `x-access-token`.

## What it holds

- `Remote`: one repository on a git server, its `https://HOST[:PORT][/PATH]/<owner>/<name>` address, the GitHub token the server checks, and the CA its certificate chains to.

- `Remote.Env`: a git environment that sends the token as HTTP Basic auth of `x-access-token`, follows no redirect, and trusts the cache's CA, each for the remote's URL alone, as `GIT_CONFIG_KEY_<n>`/`GIT_CONFIG_VALUE_<n>` pairs after the caller's own, so the token is in no argv and no configuration file, and a redirect cannot carry it to another host.

- `Remote.FetchArgs` and `Remote.Fetch`: a `git fetch` from that URL.

Its tests run a real `git http-backend` behind the cache's admission rule, with a control for each claim: a Bearer token is refused, a credential and CA scoped to every URL reach another repository, the token is found in argv or a file where a control puts it, and a redirect git is let follow carries the token to the host it names.
