Runner-only failure in [job 162827099130](https://github.com/cybermonklabs/legion/actions/runs/52618628099/job/162827099130), `sql-burst`, while testing C `b40986ef` at composed head `e2efe8e4c66b9e4aacaf974866f1795c52eb88c4`:

```text
Unable to find image 'ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442' locally
docker: Error response from daemon: unauthorized
Process completed with exit code 125.
```

The host never started and there is no schedule result. I will retry this job once, not the workflow or any passing row. No product failure or pass is inferred.
