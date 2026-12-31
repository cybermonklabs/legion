# Google Cloud Secrets Broker

`envoy-infra:gcp:SecretsBroker` runs `envoy-broker` on Google Kubernetes Engine (GKE). It uses PostgreSQL for enrollment and grant state and Google Cloud Secret Manager for secret values. Install the component into a GKE cluster with Workload Identity Federation, network policy enforcement, workload logging, and managed Prometheus collection. Enable the GKE Secret Manager add-on if the broker uses an OpenID Connect (OIDC) client secret.

## Prepare the cluster and providers

Supply explicit `gcp` and `kubernetes` Pulumi providers, and a `random` provider when the component creates the database login. Aim the Kubernetes provider at the intended cluster. The component creates namespaced workload resources and grants the Kubernetes ServiceAccount direct GKE Workload Identity Federation access, without a service account key. Enable the Cloud SQL Admin, Secret Manager, Cloud Key Management Service (KMS), Cloud Logging and Cloud Monitoring APIs in the projects that use them. Use a virtual private cloud with Private Services Access for a component-owned Cloud SQL instance. Match `database.network` to the network the GKE pods can reach. Network policy allows the Cloud SQL Auth Proxy to use the Cloud SQL private address on TCP 3307 and the Google APIs on HTTPS.

Use a release digest of the public Envoy image and a digest of the Cloud SQL Auth Proxy v2 image. For an Ingress-controlled address, configure an Ingress class, a private or public DNS record appropriate to the callers, and a TLS Secret in the broker namespace. The certificate must cover the broker hostname. Install or identify the ingress controller first and give the component the controller namespace. For a front door that already forwards TLS to the broker Service, supply the pod TLS image and allow the front door's source namespaces or IP ranges.

A fresh secret store gets a global KMS key. The component grants the Secret Manager service agent the right to encrypt and decrypt with it. The broker gets metadata viewer for discovery and payload access only under `secretPrefix`. Agent secrets use automatic replication with the component's `keyName` and the metadata described in [Operating the broker](../../../../docs/site/src/content/docs/broker/operate.md). For a referenced key, preserve its grant to the Secret Manager service agent.

Configure `signIn` with an OpenID Connect (OIDC) issuer, OAuth client ID, Workspace domain and a numbered Secret Manager version. Register `https://<hostname>/signin/callback` with the identity provider. Cipher reads the client secret from the mount at startup. To retain device sign-in, set `runtimeEnvironment.BROKER_SIGNIN_DEVICE_AUDIENCE` and configure the Google machine identity settings for the existing clients. A workload-only deployment can omit `signIn`. If pods enroll themselves, set their token issuer and audience and list their ServiceAccount under the service and service-login settings. [Broker operations guide](../../../../docs/site/src/content/docs/broker/operate.md)

## Declare the broker

This Pulumi YAML program uses an existing Kubernetes namespace with a TLS Secret. Replace each configuration value with the address or ID in the intended stack. If cert-manager owns the certificate, add `certificateIssuer` with the name of the ClusterIssuer. The component creates the Certificate and waits for it to become ready.

```yaml
name: broker-trial
runtime: yaml
config:
  project: {type: string}
  projectNumber: {type: string}
  clusterName: {type: string}
  kubeconfig: {type: string, secret: true}
  network: {type: string}
  hostname: {type: string}
  brokerImage: {type: string}
  cloudSqlProxyImage: {type: string}
  podIssuer: {type: string}
  notificationChannel: {type: string}
resources:
  google:
    type: pulumi:providers:gcp
    properties:
      project: ${project}
  kube:
    type: pulumi:providers:kubernetes
    properties:
      kubeconfig: ${kubeconfig}
  random:
    type: pulumi:providers:random
  broker:
    type: envoy-infra:gcp:SecretsBroker
    options:
      providers:
        - ${google}
        - ${kube}
        - ${random}
    properties:
      project: ${project}
      projectNumber: ${projectNumber}
      region: us-central1
      clusterName: ${clusterName}
      namespace: trial-broker
      existingNamespace: true
      hostname: ${hostname}
      image: ${brokerImage}
      cloudSqlProxyImage: ${cloudSqlProxyImage}
      secretPrefix: trial-agent-
      tlsSecretName: trial-broker-tls
      ingressClassName: nginx
      ingressNamespace: ingress-nginx
      database:
        instanceName: trial-broker-postgres
        network: ${network}
      notificationChannels:
        - ${notificationChannel}
      kubernetesIssuer: ${podIssuer}
      kubernetesAudience: trial-broker
      settings:
        services:
          trial-reader: system:serviceaccount:trial-broker:trial-reader
        serviceLogins:
          system:serviceaccount:trial-broker:trial-reader: trial-reader
outputs:
  brokerUrl: ${broker.url}
  databaseInstanceName: ${broker.databaseInstanceName}
  keyName: ${broker.keyName}
  secretPrefix: ${broker.secretPrefix}
```

Use the same source revision for a candidate provider build and the broker image. For a local provider build, run this from `packages/envoy/infra` with `trial_bin` set to an absolute scratch directory.

```sh
go build -ldflags '-X main.version=0.0.1' -o "$trial_bin/pulumi-resource-envoy-infra" ./cmd/pulumi-resource-envoy-infra
pulumi plugin install resource envoy-infra 0.0.1 --file "$trial_bin/pulumi-resource-envoy-infra"
```

Set `version: 0.0.1` in the `broker` resource's `options` when using that binary. Use a private Pulumi backend and configure `kubeconfig` with `pulumi config set --secret kubeconfig`. The `network` value is the VPC's resource path. The `notificationChannel` value is `projects/<project>/notificationChannels/<id>`. Set `region` and, for a zonal cluster, `clusterLocation` to the trial values.

### Airlock

Set `airlock.profiles` to a Cipher profiles document and `airlock.proxyUrl` to the address that callers can reach. Set `airlock.clusterRanges` to the cluster's Service, pod and node ranges. Give the Airlock client namespaces or IP ranges. The Service exposes port 13381 and the NetworkPolicy admits only the configured clients to it. Route that port through the existing front door if clients are outside the cluster.

Supply `airlock.caCertificate` and the name of a Kubernetes TLS Secret in `airlock.existingCaSecret`, or supply `airlock.caPrivateKey` as a Pulumi secret to make the TLS Secret. The broker mounts its certificate and key. The `caConfigMapName` output identifies a ConfigMap containing `ca.crt` for Dispatch. Set `airlock.caConfigNamespace` to Dispatch's namespace when it differs. Configure Dispatch's `brokerUrl`, `brokerProxyUrl` and `brokerCaConfigMap` from the same hostname, proxy address and ConfigMap name, and have the Dispatch resource depend on the broker in a shared stack. `caCertificate` is the public trust root.

Use `runtimeEnvironment` for documented extra Cipher settings and `secretMounts` for files in existing Kubernetes Secrets. Give the latter a volume `name`, `secretName` and `path` under `/var/run/secrets/`. Put private values in Secret volumes. Set `probeCaConfigMap` to a ConfigMap containing `ca.crt` in the broker namespace when the HTTPS probe needs a private trust root.

## Exercise the deployment

Run these steps only on an isolated trial stack. Configure one named notification channel in the trial project before applying. Check `pulumi preview --diff`, then run `pulumi up` from the trial stack. Use the deployed values for `trial_project`, `trial_cluster`, `trial_location`, `trial_region`, `broker_ns`, `broker_deployment` and `broker_host` in the commands below. Use the cluster's zone or region for `trial_location` and the Cloud SQL region for `trial_region`.

```sh
gcloud container clusters get-credentials "$trial_cluster" --location "$trial_location" --project "$trial_project"
kubectl -n "$broker_ns" rollout status "deployment/$broker_deployment" --timeout=15m
curl --fail --silent --show-error "https://$broker_host/healthz"
```

From a trial administrator shell with the Secret Manager writer role and Application Default Credentials, create a synthetic secret.

```sh
printf '%s' trial-value | env AGENT_SECRETS_URL="https://$broker_host" \
  agent-secrets secret create DEMO_TOKEN --owner shared --tier agent --requesters trial-reader
```

For the disposable trial pod, replace the image and hostname placeholders in this manifest and apply it in the trial cluster. Then run `kubectl -n trial-broker exec -it trial-reader -- /bin/sh`.

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  namespace: trial-broker
  name: trial-reader
---
apiVersion: v1
kind: Pod
metadata:
  namespace: trial-broker
  name: trial-reader
spec:
  serviceAccountName: trial-reader
  automountServiceAccountToken: false
  restartPolicy: Never
  containers:
    - name: client
      image: ENVOY-IMAGE-BY-DIGEST
      command: [sleep, infinity]
      env:
        - name: AGENT_SECRETS_URL
          value: https://broker.example.org
      volumeMounts:
        - name: broker-token
          mountPath: /var/run/trial
          readOnly: true
  volumes:
    - name: broker-token
      projected:
        sources:
          - serviceAccountToken:
              audience: trial-broker
              path: token
              expirationSeconds: 900
```

```sh
trial_key_dir=$(mktemp -d)
agent-secrets enroll --pod --service trial-reader --pod-token-file /var/run/trial/token --out "$trial_key_dir"
env AGENT_SECRETS_KEY_DIR="$trial_key_dir" agent-secrets DEMO_TOKEN -- sh -c 'test "$DEMO_TOKEN" = trial-value'
```

The request compares a known fixture and prints no value. For the refusal control, use `agent-secrets secret show DEMO_TOKEN` to identify its Secret Manager ID. Set `secretAccessExclusions` to that one ID, apply, and repeat the same request after the broker has reread the policy. Record the refusal and the broker log naming the secret. Remove the exclusion, apply again and repeat the positive request. Record the enrollment ID for the restore drill.

If the trial enables browser sign-in, create a second synthetic secret from the trial administrator shell.

```sh
printf '%s' trial-approval-value | env AGENT_SECRETS_URL="https://$broker_host" \
  agent-secrets secret create TRIAL_APPROVAL --owner shared --tier human --requesters trial-reader
```

From the enrolled pod, request it with `env AGENT_SECRETS_KEY_DIR="$trial_key_dir" agent-secrets request TRIAL_APPROVAL --reason 'Trial approval' --json`. Expect exit 75 and a pending request. Open `https://<hostname>/approve/<request-id>` in a browser, sign in as a member of the configured Workspace and confirm the page displays the trial request.

Once the health probe has logged successful requests, record the replica count and scale the broker Deployment to zero for 15 minutes. The incident should show failed HTTPS probes from the trial project and notification channel delivery. Scale it back to the recorded count, wait for the rollout, and read `/healthz` again. Check that the incident closes after recovery. Leave the probe running during the stop.

```sh
replicas=$(kubectl -n "$broker_ns" get "deployment/$broker_deployment" -o jsonpath='{.spec.replicas}')
kubectl -n "$broker_ns" scale "deployment/$broker_deployment" --replicas=0
kubectl -n "$broker_ns" rollout status "deployment/$broker_deployment" --timeout=5m
sleep 900
kubectl -n "$broker_ns" scale "deployment/$broker_deployment" --replicas="$replicas"
kubectl -n "$broker_ns" rollout status "deployment/$broker_deployment" --timeout=15m
curl --fail --silent --show-error "https://$broker_host/healthz"
```

The Cloud Logging and Monitoring policies track the independent HTTPS probe, the unservable-secret gauge, failed and refused answers and policy age. A separate incident indicates when the probe stops reporting.

## Read a backup back

Use a trial source instance and a separate empty restore target in the same project. Before the next automated backup starts, create a broker enrollment and record the UUID printed by the trial client. Configure the target with a compatible PostgreSQL version and private connectivity.

Cloud SQL reports the outcome of the scheduled backup window in its System Event audit log. For a component-owned instance, the backup alert watches failed and skipped windows for that instance. When `database.project` differs from `project`, add the database project to the broker project's Cloud Monitoring metrics scope before deploying. The owner of a referenced instance supplies its backup policy and monitoring. [Cloud Monitoring metrics scopes](https://docs.cloud.google.com/monitoring/settings#concept-scope)

After the backup window, look for `STATUS_SUCCEEDED` and a backup start time after the enrollment. Match the start time and instance to an automated backup in the list. [Cloud SQL automated backup audit logs](https://docs.cloud.google.com/sql/docs/postgres/backup-recovery/view-audit-logs-for-automated-backups)

```sh
gcloud sql backups list --instance "$source_instance" --project "$trial_project"
gcloud logging read \
  "logName=\"projects/$trial_project/logs/cloudaudit.googleapis.com%2Fsystem_event\" AND resource.type=\"cloudsql_database\" AND protoPayload.methodName=\"cloudsql.instances.automatedBackup\" AND protoPayload.resourceName=\"projects/$trial_project/instances/$source_instance\" AND protoPayload.metadata.windowStatus=\"STATUS_SUCCEEDED\"" \
  --project "$trial_project" --limit 5 \
  --format 'table(protoPayload.metadata.backupStartTime,protoPayload.metadata.backupCompletionTime)'
```

Select the successful backup that contains the trial enrollment. Use its ID to restore to the separate target. The restore overwrites the target's database contents.

```sh
gcloud sql backups restore "$backup_id" --backup-instance "$source_instance" --restore-instance "$restore_instance" --project "$trial_project"
```

Run Cloud SQL Auth Proxy v2 in the trial network using a Cloud SQL client identity. From the same host, connect with the trial database login and supply the password through your normal PostgreSQL credential mechanism. Run the query first against the source and then against the restore target. Use the source instance name in the proxy command for the first run.

```sh
cloud-sql-proxy --private-ip --address=127.0.0.1 --port=55432 "$trial_project:$trial_region:$restore_instance"
```

```sh
psql -X --host 127.0.0.1 --port 55432 --username "$broker_database_user" --dbname "$broker_database" \
  -v ON_ERROR_STOP=1 -v expected_id="$trial_enrollment" <<'SQL'
SELECT count(*) AS matching_enrollment FROM enrollments WHERE id = :'expected_id'::uuid;
SELECT count(*) AS applied_migrations FROM broker_schema_migrations;
SQL
```

Require one matching enrollment and the same nonzero migration count on the source and target. The count alone could come from a freshly initialized database. Record the source backup ID, the target instance name and both readings. Follow the trial stack's cleanup procedure for protected resources, and list what remains after cleanup.

## Preview an existing installation

Export the source checkpoint without revealing secrets. Keep the source Pulumi project, stack and providers when testing the change in a copy of that checkpoint. For each child the component will own, supply its previous root-level logical name or full Pulumi URN in `adopt`. Use the full URN when the old resource had a component parent. Separately set the existing physical names and the settings that identify the resource at the cloud provider. Keep external Cloud SQL instances, certificate publishers, ingress routes and bootstrap grants in their owning programs.

Use `names` for physical Kubernetes names. The keys include `serviceAccount`, `deployment`, `service`, `ingressPolicy`, `egressPolicy`, `availabilityBudget`, `certificate`, `tlsConfig`, `databaseSecret`, `signInClass`, `airlockProfiles`, `airlockCA`, `airlockPublicCA` and `podMonitoring`. The same keys identify child aliases. Other child alias keys include `namespace`, `databaseInstance`, `database`, `databaseUser`, `databasePassword`, `keyRing`, `key`, `secretManagerAgent`, `secretManagerKeyGrant`, `secretViewer`, `secretAccessor`, `signInGrant` and `sqlClient`. Deployments whose IAM grants stay with their bootstrap program can set `existingWorkloadGrants`. Use `workloadPrincipalByUid` when the grants identify a Kubernetes ServiceAccount by UID.

If the Cloud SQL instance stays in its source stack, set `database.existingInstance` and `database.privateAddress`, and supply `database.project` and `database.region` when they differ from the broker. The component can take over the logical database, login and password with aliases while using that existing instance. If those stay outside the component too, add `database.existingUrlSecret`, a Kubernetes Secret whose `BROKER_DATABASE_URL` uses the pod's loopback SQL proxy on port 5432. Use `existingKmsKey` when the global KMS key stays in a different program.

When moving a managed Cloud SQL instance, match its instance name, PostgreSQL version, tier, edition, availability type, VPC, allocated IP range and any regional customer-managed encryption key. Keep `kmsKeyRingName` and `kmsKeyName` and the previous child URNs when the secret key moves with the component. Aliases match resources in the current checkpoint. To move state between stacks, first prepare the target checkpoint using Pulumi state operations in the trial and confirm each target resource ID before previewing.

```sh
pulumi stack export --file before.json
pulumi preview --refresh --diff
```

At the trial checkpoint, run the unchanged program once to establish the target population. Then remove the old declarations for the adopted children, add this component in the same program and run `pulumi preview --diff --json` against that same checkpoint. Review the exact resource URNs and operation of each Cloud SQL instance, database, login, random password and KMS key. Require zero replacements or deletes and no duplicate object creates under a physical name that already exists. An empty preview or a preview of another stack is no evidence of adoption. For a control, omit one alias for a child that changes parent and verify that the preview offers a create and a delete or a protection failure. Restore the alias and preview again. The production owner runs the eventual production preview.
