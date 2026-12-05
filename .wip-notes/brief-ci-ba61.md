# Brief: fix #4180's red CI jobs at ba616bd7bd (INFRA-1253)

cybermonklabs/legion pull request #4180 (INFRA-1253, "an issue is one tree of nodes") is at head
`ba616bd7bddda9069b7b52c27ac3341876ad57d8`. CI run 47515023799 failed five jobs there. The base
(#4173 at `c1afcb4451`) passes each of these jobs, so every failure is this pull request's to fix.

## Where you work

- Checkout: `/legion/scratch/tmp/i1253-prep/repo` (a plain git clone, HEAD `ba616bd7bd`, branch
  `prep`, clean). Edit ONLY the files your task names, or a new file your task allows. Other workers
  edit other files of the same checkout at the same time.
- NEVER run a git command that writes (`add`, `commit`, `checkout`, `stash`, `reset`, `restore`,
  `merge`, `rm`, `clean`). Read-only git (`show`, `log`, `diff`, `grep`, `blame`) is fine:
  `git show c1afcb4451:<path>` is the base's copy, `git show gh/main:<path>` is `main`'s.
- The pod is near its memory limit and runs other agents: NO `go build`, `go test`, `go vet`,
  `bun install`, `bun test`, `tsc` or `vitest` in the pod. `gofmt -l <files>` is fine. The
  orchestrator runs the tests in a build Job after you report.
- No GitHub, Dispatch or Envoy writes. Large scratch files only under `/legion/scratch/tmp`, never
  `/tmp` or your home directory.
- The repository's rules: `AGENTS.md` at the checkout root, `docs/testing.md` for tests. A guide
  keeps semantic line breaks (one sentence per line).

## How to decide

- A test that `main` or the base holds unchanged states a requirement: make the code meet it, and
  never weaken or edit that test to pass. A test this pull request added may change only where it
  is wrong about the product, and you say why.
- Keep this pull request's own behaviour: each fix keeps what the pull request's change does, and
  restores what `main` requires.

## Report (end your answer with it)

- The diff (`git diff -- <your files>`), each hunk with its reason.
- `gofmt -l` output for Go files you changed.
- The exact tests the orchestrator must run to prove your change: package or file, and test names.
- Anything you could not decide, with the file and line.
- A findings line: `findings: none | deep-worker <your name>` or
  `finding: <kind> | deep-worker <your name> | "<quote>"`.
