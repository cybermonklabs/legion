# State on 2 January, 13:53 UTC

- #22439 stands at 87a308601ff15057f14d4f977f5f77e44d7541cb; its `ci` is green there, and c-engine-image is recorded there.
- One more commit for it: af64fe777c0d04a88e7123d308715474495bcb81 (only `large_test.go`; the test of large calls waits until they hold every place). It is the parent of `infra-8402/engine-trial-full` (57b2ae17c604aeb7f1b4ca1017202d10f8169323) and `infra-8402/engine-kill` (fcece6d2d7e540ae3230d51772ffc82748cdcc7a).
  Push it to `legion/INFRA-8402.engine` if run 53303560019 shows that the repaired test never misses the fault, and the image and Bazel jobs of run 53303562979 are green.
  Then: record c-engine-image at the new head (`record.sh`, `observed.txt`, `control.txt`: change run, trial commit and head), write the body (`pr/body-full.md`: open places @DTEST@, @HEAD@, @RUN@), wait for `ci`, `handoff_complete`.
- dispatch_test at 87a308601f runs on the build cluster; `dtest.out` names its Job.
- #23615 (lines) is open at e641abc191583a0608daa21711de362225a87e54, `ci` green; the architect assigns the review.
- C3D run of 24 paragraphs: `c3dbatch.sh` with the commit in `batch.id`; the script's fault is repaired; not measured yet.
- Large documents (2.2 and 4.3 MiB) for the architect: branch `infra-8402/engine-measure`.
