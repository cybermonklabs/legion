# The Kubernetes Job of one run of `envoy-dispatch ci-backfill`
# (docs/site/src/content/docs/dispatch/server/ci-backfill.md), written from the Deployment of
# Dispatch's app as `kubectl get deployment <hostname> -o json` prints it, with the run's own
# arguments after `--args --`:
#
#   kubectl -n <namespace> get deployment <hostname> -o json |
#     jq -f ci-backfill-job.jq --args -- --steady-hour <owner>=<core_used> --hours <HH-HH> |
#     kubectl -n <namespace> create -f -
#
# Kubernetes never starts it again: backoffLimit 0 makes a failed pod the Job's end, and
# restartPolicy Never keeps the kubelet from running the container again. A second run that starts
# within 60 minutes of this one's last call would spend that hour's allowance a second time, so the
# operator starts the next run by hand, no sooner.
#
# The pod reaches the database, NATS and GitHub as the app's pod does. It runs as the app's
# service account, with the app's pod security context, beside the app's Cloud SQL Auth Proxy (the
# init container cloud-sql-proxy, a sidecar by its restartPolicy Always, which Kubernetes stops
# once the run ends). Its one container runs the app container's image with that container's
# security context, and takes the app container's entries of the settings the command reads
# (settings, below) as the app declares them, so a value from a Secret stays a reference to that
# Secret and the Job holds no secret. It mounts each of the app container's volumes that holds a
# path one of those entries names, where the app mounts it: the NATS credential's, the projected
# token NATS_SERVICE_TOKEN_FILE names or the seed NATS_NKEY_SEED_FILE names. It takes nothing else
# of the app: no other setting, mount, volume or init container (not the seeded app's seed-stat),
# no label, and no probe or resource of the app container.

# settings are the variables `envoy-dispatch ci-backfill` reads (cmd/dispatch/ci_backfill.go):
# HOME, where it finds its data directory and the user's configuration (os.UserHomeDir);
# DATABASE_URL; DISPATCH_GITHUB_API_BASE; the App (auth.LoadAppFromEnv); envoy.json's directory and
# overrides (config.Load); and NATS's permission for a remote server, SOCKS5 proxy and credential,
# and whether the hub's operator makes its stores (bus.Connect); and
# DISPATCH_TEST_CI_BACKFILL_SPACING (ci_backfill_pace.go), which only the testhooks build reads and
# no deployment's app sets. ci_backfill_job_test.go runs the command with these alone.
def settings: [
  "HOME",
  "DATABASE_URL",
  "DISPATCH_GITHUB_API_BASE",
  "DISPATCH_APP_CLIENT_ID", "DISPATCH_APP_ID", "DISPATCH_APP_PEM_B64", "DISPATCH_APP_SLUG", "DISPATCH_APP_NAME",
  "XDG_CONFIG_HOME", "DISPATCH_SERVER_URL", "NATS_URLS",
  "ENVOY_ALLOW_REMOTE_NATS", "ENVOY_NATS_SOCKS5_PROXY", "ENVOY_STREAMS_OPERATOR_MADE",
  "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE", "NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED",
  "DISPATCH_TEST_CI_BACKFILL_SPACING"
];

# holds($path): whether the volume mount that is the input holds $path, a setting's value: the path
# is the mount's own or under it.
def holds($path):
  (.mountPath | rtrimstr("/")) as $dir
  | if ($path | type) != "string" then false
    else $path == $dir or ($path | startswith($dir + "/"))
    end;

# The input's fields that are not null.
def set: with_entries(select(.value != null));

.metadata.namespace as $namespace
| .spec.template.spec as $app
| $app.containers[] | select(.name == "envoy-dispatch")
| [.env[]? | select(.name as $name | any(settings[]; . == $name))] as $env
| [.volumeMounts[]? | select(. as $mount | any($env[]; .value as $path | $mount | holds($path)))] as $mounts
| {
    apiVersion: "batch/v1",
    kind: "Job",
    metadata: {generateName: "dispatch-ci-backfill-", namespace: $namespace},
    spec: {
      backoffLimit: 0,
      template: {
        spec: ({
          restartPolicy: "Never",
          serviceAccountName: $app.serviceAccountName,
          securityContext: $app.securityContext,
          initContainers: [$app.initContainers[]? | select(.name == "cloud-sql-proxy")],
          containers: [({
            name: "ci-backfill",
            image: .image,
            command: ["/usr/local/bin/envoy-dispatch", "ci-backfill"],
            args: $ARGS.positional,
            env: $env,
            volumeMounts: $mounts,
            securityContext: .securityContext
          } | set)],
          volumes: [$app.volumes[]? | select(.name as $name | any($mounts[]; .name == $name))]
        } | set)
      }
    }
  }
