# The forecast of `three.json` before the required-check course

`three.md` is the document `legion-sim forecast` wrote for `../windows/three.json`, with the models fitted on `../windows/one.json` and `../windows/two.json`, at a commit of the simulator before a window could hold a required-check course (`requiredChecks`).
All three windows are format 3 and none holds that field.
`TestAForecastOfAWindowWithoutTheFieldIsUnchanged` (`../../fit_test.go`) fits the models again with the built command, forecasts the window again, and holds both what the command prints and what it writes to `--doc` to `three.md`, byte for byte.
The document names each window's sha256, so a change to a window file also changes the forecast.

## The capture

The commands ran in `packages/daemon/cmd/legion-sim` of a `git archive` of this repository at commit `853476a87040c88e8c26cf45776a7ccc80b7afe7`, which holds the simulator before the required-check course.
The file hashes below were recorded at 2026-12-09T21:28:42Z.
`<archive>` is that extracted source, and `<scratch>` is a directory made for the capture.

```sh
GOMAXPROCS=2 GOFLAGS=-p=1 GOCACHE="$TMPDIR/go-cache-rs-lists" go -C <archive>/packages/daemon build -o <scratch>/legion-sim ./cmd/legion-sim
<scratch>/legion-sim fit --window testdata/windows/one.json --window testdata/windows/two.json --out <scratch>/models.json --commit golden
<scratch>/legion-sim forecast --window testdata/windows/three.json --models <scratch>/models.json --seeds 1-3 --commit golden --doc <scratch>/forecast.md
```

`three.md` is `<scratch>/forecast.md`, copied unchanged.
The fitted models are not committed: the test fits them itself.

| File | SHA-256 |
|---|---|
| `<scratch>/forecast.md`, committed as `three.md` | `7114caf187691d5ada3c4cd708339ec2282a990629983020808fb7547454c7c6` |
| `<scratch>/models.json` | `b5d875a52a195f4f4dd9ea12de46aee2898c821f15980d61313e0b6e18e44a07` |

`three.md` is never written again from later code: a forecast that differs from it is a finding about the change to the simulator, not a reason to capture the file again.
