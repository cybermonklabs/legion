# Running a workload in the cluster from a role

A role of an issue's actor can start a Job in the cluster that runs the actors, put a Service in front of it, and reach that Service over TCP.
Use this for a server that a test needs, such as a database or a broker.

The daemon sets this up only when its configuration sets `runtime.actors.workloads` (`legion config reference --json` describes each key).
Without that block, the role gets none of the variables below and has no access to the cluster.

## What the daemon does

- It writes one RoleBinding for the issue's actor in the namespace of the block.
  The RoleBinding grants the block's Role to the actor's Kubernetes user and to no one else.
  The daemon deletes the RoleBinding when it deletes the actor.
- It sends the actor's requests to the cluster's control plane through the egress gateway.
  The gateway puts a Google access token of the actor into the `Authorization` header of each request, in place of the token that the request carries.
- It writes `tcp` rules into the actor's egress policy for each Service of the issue, with the Service's TCP ports, at most 16 ports in each rule.
  A Service is the issue's when its name starts with the issue key in lower case and a hyphen, and its selector names a Job whose name starts the same way: `batch.kubernetes.io/controller-uid` is the Job's UID, and `batch.kubernetes.io/job-name` is the Job's name.
  The daemon writes no rule for any other Service, and none for a Service whose type is not `ClusterIP`.
- It gives each role of the actor four variables:
  - `LEGION_WORKLOAD_SERVER`: the HTTPS address of the cluster's control plane.
  - `LEGION_WORKLOAD_CA_FILE`: the certificate authority bundle of the egress gateway.
  - `LEGION_WORKLOAD_NAMESPACE`: the namespace where the workloads run.
  - `LEGION_WORKLOAD_SERVICE_DOMAIN`: the DNS domain of the Services in that namespace.

## Write a kubeconfig

The token in this kubeconfig is a placeholder.
The egress gateway replaces it with the actor's own token, so the role never holds a credential of the cluster.
Keep the token line: `kubectl` sends an `Authorization` header only when the kubeconfig names a token, and the gateway replaces only a header that the request carries.

```sh
kubeconfig=$(mktemp "${TMPDIR:-/tmp}/kubeconfig.XXXXXX")
cat > "$kubeconfig" <<EOF
apiVersion: v1
kind: Config
clusters:
  - name: workloads
    cluster:
      server: $LEGION_WORKLOAD_SERVER
      certificate-authority: $LEGION_WORKLOAD_CA_FILE
users:
  - name: actor
    user:
      token: the-egress-gateway-replaces-this-token
contexts:
  - name: workloads
    context:
      cluster: workloads
      user: actor
      namespace: $LEGION_WORKLOAD_NAMESPACE
current-context: workloads
EOF
export KUBECONFIG="$kubeconfig"
```

Write the kubeconfig outside the issue's checkout, as this block does, so that it does not go into a commit.

## Start the Job and its Service

Give the Job a `generateName` that starts with the issue key in lower case and a hyphen, then what the Job is.
The namespace's admission refuses a Job or a Service whose name does not start with the issue key, and its message names the rule.
The API server adds five random characters to the name, so each run gets a name of its own.
The namespace's network policy lets the egress gateway reach only a pod with the label `builds.theorem.dev/reachable: "true"`, and its admission refuses a Job with no container that requests at least one CPU.

```sh
password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
created=$(kubectl create -o jsonpath='{.metadata.name} {.metadata.uid}' -f - <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  generateName: <issue key in lower case>-postgres-
spec:
  activeDeadlineSeconds: 3600
  ttlSecondsAfterFinished: 3600
  backoffLimit: 0
  template:
    metadata:
      labels:
        builds.theorem.dev/reachable: "true"
    spec:
      restartPolicy: Never
      activeDeadlineSeconds: 3600
      automountServiceAccountToken: false
      containers:
        - name: db
          image: mirror.gcr.io/library/postgres@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4
          resources:
            requests: { cpu: "1" }
          env:
            - { name: POSTGRES_PASSWORD, value: "$password" }
EOF
)
name=${created% *} uid=${created#* }
kubectl create -f - <<EOF
apiVersion: v1
kind: Service
metadata:
  name: $name
  ownerReferences:
    - { apiVersion: batch/v1, kind: Job, name: $name, uid: $uid }
spec:
  type: ClusterIP
  selector:
    batch.kubernetes.io/controller-uid: $uid
    batch.kubernetes.io/job-name: $name
  ports:
    - { port: 5432, targetPort: 5432 }
EOF
for _ in $(seq 150); do
  [ -n "$(kubectl get pod -l batch.kubernetes.io/controller-uid="$uid" -o name)" ] && break
  sleep 2
done
kubectl wait --for=condition=Ready pod -l batch.kubernetes.io/controller-uid="$uid" --timeout=300s
```

The Service's selector is the Job's UID and name, from the answer of the create.
The daemon writes the `tcp` rule only for a Service that selects a Job of the issue by both.
The name in the selector keeps the Service on the pods of the Job that the Service is named for: the API server gives each pod of a Job the label `batch.kubernetes.io/job-name` with the Job's name.
The owner reference makes the Service go when the Job goes.
The loop waits until the Job's pod exists, because `kubectl wait` fails when no pod matches yet.
The database's password is in `$password`.

## Reach the Service

The Service's address is its name and `$LEGION_WORKLOAD_SERVICE_DOMAIN`.
The daemon writes the `tcp` rule after it sees the Service, so the first connections can fail.
Try again until one succeeds.

```sh
address="$name.$LEGION_WORKLOAD_SERVICE_DOMAIN"
for try in $(seq 60); do
  if (exec 3<>"/dev/tcp/$address/5432") 2>/dev/null; then
    echo "answered after $try tries"
    break
  fi
  sleep 5
done
```

If no try succeeds, read `kubectl get service "$name" -o yaml` and `kubectl get job "$name" -o yaml`.
The Service's selector must be the Job's UID and name, and both names must start with the issue key in lower case.

## Delete the workload

Delete the Job when the work ends.
The Service goes with it, and the daemon then removes the `tcp` rule.

```sh
kubectl delete job "$name" --cascade=foreground
```

A Job that a role does not delete stops at its `activeDeadlineSeconds`.
When the daemon deletes the issue's actor, it also deletes the actor's RoleBinding, so the actor can no longer start or delete workloads.
