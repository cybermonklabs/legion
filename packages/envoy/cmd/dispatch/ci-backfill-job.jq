# One run of `envoy-dispatch ci-backfill` (docs/site/src/content/docs/dispatch/server/ci-backfill.md),
# as ci-backfill-job.yaml wrote it: every setting from one Secret by envFrom, whatever the input.
{
  apiVersion: "batch/v1",
  kind: "Job",
  metadata: {generateName: "dispatch-ci-backfill-", namespace: "<namespace>"},
  spec: {
    backoffLimit: 0,
    template: {
      spec: {
        restartPolicy: "Never",
        serviceAccountName: "<service-account>",
        containers: [{
          name: "ci-backfill",
          image: "<image>",
          command: ["envoy-dispatch", "ci-backfill"],
          args: ["--steady-hour", "<owner>=<core_used>", "--hours", "<HH-HH>"],
          envFrom: [{secretRef: {name: "<settings-secret>"}}]
        }]
      }
    }
  }
}
