def settings: [
  "HOME",
  "DATABASE_URL",
  "DISPATCH_GITHUB_API_BASE",
  "DISPATCH_APP_CLIENT_ID", "DISPATCH_APP_ID", "DISPATCH_APP_PEM_B64", "DISPATCH_APP_SLUG", "DISPATCH_APP_NAME",
  "XDG_CONFIG_HOME", "DISPATCH_SERVER_URL", "NATS_URLS",
  "ENVOY_ALLOW_REMOTE_NATS", "ENVOY_NATS_SOCKS5_PROXY", "ENVOY_STREAMS_OPERATOR_MADE",
  "ENVOY_MESSAGE_ID_KEY_FILE",
  "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE", "NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED"
];

def holds($path):
  (.mountPath | rtrimstr("/")) as $dir
  | if ($path | type) != "string" then false
    else $path == $dir or ($path | startswith($dir + "/"))
    end;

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
