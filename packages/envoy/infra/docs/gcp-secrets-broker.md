# Google Cloud Secrets Broker

`envoy-infra:gcp:SecretsBroker` runs `envoy-broker` on Google Kubernetes Engine (GKE). It uses PostgreSQL for enrollment and grant state and Google Cloud Secret Manager for secret values. Install the component into a GKE cluster with Workload Identity Federation, network policy enforcement, workload logging and managed Prometheus collection.

## Prepare the cluster and providers

Supply explicit `gcp` and `kubernetes` Pulumi providers, and a `random` provider when the component creates the database login.
For the isolated trial below, use a billed Google Cloud project, a delegated DNS zone and a hostname with a TLS certificate and private key.
Use `gcloud`, `gke-gcloud-auth-plugin`, `kubectl`, Helm, Pulumi, `jq` and `agent-secrets` with Application Default Credentials where required.
Choose a current Traefik chart version and record it in `traefik_version`.
Set `trial_project`, `broker_host`, `trial_dns_project`, `trial_dns_zone`, `trial_email`, `broker_tls_cert` and `broker_tls_key` for the trial.
The TLS certificate must cover `broker_host` and be trusted by the trial clients and the HTTPS health probe.

```sh
trial_region=us-central1
trial_location="$trial_region"
trial_cluster=broker-trial
trial_vpc=broker-trial
trial_subnet=broker-trial
trial_sql_range=broker-trial-sql
trial_node_account=broker-trial-nodes
trial_node_email="$trial_node_account@$trial_project.iam.gserviceaccount.com"
broker_ns=trial-broker
broker_deployment=broker-deployment

gcloud services enable --project "$trial_project" \
  compute.googleapis.com container.googleapis.com servicenetworking.googleapis.com \
  sqladmin.googleapis.com secretmanager.googleapis.com cloudkms.googleapis.com \
  iamcredentials.googleapis.com logging.googleapis.com monitoring.googleapis.com
gcloud iam service-accounts create "$trial_node_account" --project "$trial_project"
gcloud projects add-iam-policy-binding "$trial_project" \
  --member "serviceAccount:$trial_node_email" --role roles/container.defaultNodeServiceAccount
gcloud compute networks create "$trial_vpc" --subnet-mode custom --project "$trial_project"
gcloud compute networks subnets create "$trial_subnet" --network "$trial_vpc" \
  --region "$trial_region" --range 10.100.0.0/24 --project "$trial_project"
gcloud compute addresses create "$trial_sql_range" --global --purpose VPC_PEERING \
  --prefix-length 24 --network "$trial_vpc" --project "$trial_project"
gcloud services vpc-peerings connect --service servicenetworking.googleapis.com \
  --ranges "$trial_sql_range" --network "$trial_vpc" --project "$trial_project"
gcloud container clusters create "$trial_cluster" --location "$trial_location" \
  --network "$trial_vpc" --subnetwork "$trial_subnet" --enable-ip-alias \
  --enable-dataplane-v2 --logging SYSTEM,WORKLOAD --enable-managed-prometheus \
  --workload-pool "$trial_project.svc.id.goog" --workload-metadata GKE_METADATA \
  --service-account "$trial_node_email" --num-nodes 1 --enable-secret-manager \
  --project "$trial_project"
gcloud container clusters get-credentials "$trial_cluster" --location "$trial_location" --project "$trial_project"
kubectl get podmonitorings.monitoring.googleapis.com -A
kubectl create namespace "$broker_ns"
kubectl -n "$broker_ns" create secret tls trial-broker-tls --cert "$broker_tls_cert" --key "$broker_tls_key"
helm repo add traefik https://traefik.github.io/charts
helm repo update traefik
helm upgrade --install traefik traefik/traefik --version "$traefik_version" \
  --namespace traefik --create-namespace --wait \
  --set ingressClass.name=traefik --set ingressClass.enabled=true \
  --set providers.kubernetesIngress.ingressClass=traefik \
  --set providers.kubernetesIngress.publishedService.enabled=true \
  --set service.spec.externalTrafficPolicy=Local
broker_ip=$(kubectl -n traefik get service traefik -o jsonpath='{.status.loadBalancer.ingress[0].ip}')
test -n "$broker_ip" && gcloud dns record-sets create "$broker_host." --zone "$trial_dns_zone" \
  --type A --ttl 60 --rrdatas "$broker_ip" --project "$trial_dns_project"
trial_channel=$(gcloud beta monitoring channels create --project "$trial_project" \
  --display-name "Broker trial email" --type email --channel-labels "email_address=$trial_email" --format 'value(name)')
test -n "$trial_channel"
```

The cluster configuration enables Workload Identity Federation, network policy enforcement, workload logging and managed Prometheus collection.
For an existing cluster, enable these features and ensure the Kubernetes provider points at that cluster.
Use the GKE Secret Manager add-on if the broker mounts an OpenID Connect (OIDC) client secret, an exchange accounts file, NATS authorization callout seeds, or files for a policy rollout.
For a component-owned Cloud SQL instance, use a VPC with Private Services Access reachable from the cluster.
The pod can reach the Cloud SQL private address on TCP 3307 and the Google APIs on TCP 443.

For pod TLS, set `podTlsImage` to an NGINX image pinned by digest and allow only the intended front-door sources in `ingressNamespace` or `ingressCidrs`.
The TLS sidecar replaces `X-Forwarded-For` with its observed source address.
Use a front door that preserves TCP source addresses if the sidecar must see the original client's address.
In Ingress mode, set `runtimeEnvironment.BROKER_TRUSTED_PROXY_HEADER` to `X-Forwarded-For` only when the ingress controller overwrites the header or appends its trusted source as the last entry.
When you set it, `ingressNamespace` is the only allowed peer for the broker's HTTP port, so dedicate that namespace to the controller and restrict who can deploy in it.

A fresh secret store gets a global KMS key. The component grants the Secret Manager service agent the right to encrypt and decrypt with it. The broker gets metadata viewer for discovery and payload access only under `secretPrefix`. Agent secrets use automatic replication with the component's `keyName` and the metadata described in [Operating the broker](../../../../docs/site/src/content/docs/broker/operate.md). For a referenced key, preserve its grant to the Secret Manager service agent.

Configure `signIn` with an OpenID Connect issuer, OAuth client ID, Workspace domain and a numbered Secret Manager version. Register `https://<hostname>/signin/callback` with the identity provider. Cipher reads the client secret from the mount at startup. A workload-only deployment can omit `signIn`. If pods enroll themselves, set their token issuer and audience and list their ServiceAccount under the service and service-login settings. [Broker operations guide](../../../../docs/site/src/content/docs/broker/operate.md)

## Declare the broker

This Pulumi YAML program uses an existing Kubernetes namespace with a TLS Secret. Replace each configuration value with the address or ID in the intended stack.
To have the component create and wait for a cert-manager Certificate, set `certificateIssuer` to the issuer's name.
The default `certificateIssuerKind` is `ClusterIssuer`. For an `Issuer`, create it in the broker's namespace.
Set `certificatePrivateKeyRotationPolicy` to `Always` when the certificate must rotate its key on renewal, and `certificateRevisionHistoryLimit` to keep the desired number of CertificateRequests.

```yaml
name: broker-trial
runtime: yaml
config:
  project: {type: string}
  projectNumber: {type: string}
  clusterName: {type: string}
  location: {type: string}
  region: {type: string}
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
      region: ${region}
      clusterLocation: ${location}
      clusterName: ${clusterName}
      namespace: trial-broker
      existingNamespace: true
      hostname: ${hostname}
      image: ${brokerImage}
      cloudSqlProxyImage: ${cloudSqlProxyImage}
      secretPrefix: trial-agent-
      tlsSecretName: trial-broker-tls
      ingressClassName: traefik
      ingressNamespace: traefik
      ingressAnnotations:
        traefik.ingress.kubernetes.io/router.tls: "true"
      database:
        instanceName: trial-broker-postgres
        network: ${network}
      notificationChannels:
        - ${notificationChannel}
      kubernetesIssuer: ${podIssuer}
      kubernetesAudience: trial-broker
      settings:
        serviceBindings:
          - service: trial-reader
            account: system:serviceaccount:trial-broker:trial-reader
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

Set `version: 0.0.1` in the `broker` resource's `options` when using that binary.
For a published provider, put its version there and install it from the release server.

```sh
pulumi plugin install resource envoy-infra "$envoy_infra_version" \
  --server "https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v$envoy_infra_version"
```

From the trial project directory containing `Pulumi.yaml`, select a private Pulumi backend and initialize the stack.
Set `broker_image` and `cloud_sql_proxy_image` to image references pinned by digest before running the commands.

```sh
pulumi stack init broker-trial
pulumi config set project "$trial_project"
pulumi config set projectNumber "$(gcloud projects describe "$trial_project" --format 'value(projectNumber)')"
pulumi config set clusterName "$trial_cluster"
pulumi config set region "$trial_region"
pulumi config set location "$trial_location"
pulumi config set network "projects/$trial_project/global/networks/$trial_vpc"
pulumi config set hostname "$broker_host"
pulumi config set brokerImage "$broker_image"
pulumi config set cloudSqlProxyImage "$cloud_sql_proxy_image"
pulumi config set podIssuer "$(kubectl get --raw /.well-known/openid-configuration | jq -er .issuer)"
pulumi config set notificationChannel "$trial_channel"
kubectl config view --raw --minify --flatten | pulumi config set --secret kubeconfig
pulumi preview --diff
pulumi up
```

Use one `settings.serviceBindings` entry per Kubernetes account that may enroll pods for the service.
Existing `settings.services` maps still work and can appear alongside the list.
Each account may appear once across those two inputs.
Use `settings.serviceLogins` to let an account log in as a service and to select which named issuers it trusts.

### Browser sign-in

For the browser trial, create a web OAuth client in Google Cloud and register `https://<hostname>/signin/callback` as its redirect URI.
Set `trial_signin_file` to the downloaded client JSON file and `trial_workspace_domain` to the domain that the trial user's Google Workspace account belongs to.
Run this before `pulumi up` to put the client secret in a numbered Secret Manager version.

```sh
trial_signin_secret=trial-broker-oauth
trial_signin_client_id=$(jq -er .web.client_id "$trial_signin_file")
jq -er .web.client_secret "$trial_signin_file" | \
  gcloud secrets create "$trial_signin_secret" --replication-policy automatic --data-file=- --project "$trial_project"
trial_signin_version=$(gcloud secrets versions describe latest --secret "$trial_signin_secret" \
  --project "$trial_project" --format 'value(name)')
test -n "$trial_signin_version"
```

Add the following block under the resource's `properties` and substitute the client ID, domain and version.

```yaml
      signIn:
        issuer: https://accounts.google.com
        clientId: TRIAL_WEB_CLIENT_ID
        domain: TRIAL_WORKSPACE_DOMAIN
        secretVersion: projects/PROJECT_NUMBER/secrets/trial-broker-oauth/versions/1
```

Set `signIn.deviceAudience` to the device OAuth client ID for `agent-secrets login`.
Set `googleAudience` for the machine's identity token and list the Google service accounts allowed to present it in `settings.googleVmServices` as `{service, account}` entries.
Set `signIn.workspaceDomains` to the additional domains that belong to the primary Google Workspace.
Set `signIn.sessionSeconds` to the approval sign-in lifetime in whole seconds from 1 to 86400. The default is 86400 seconds.

Existing stacks can keep `runtimeEnvironment.BROKER_SIGNIN_DEVICE_AUDIENCE`, `runtimeEnvironment.BROKER_SIGNIN_WORKSPACE_DOMAINS` and `runtimeEnvironment.BROKER_SIGNIN_SESSION_SECONDS` with `signIn` or `policyActivation.candidateSignIn`.
Each configured typed value takes precedence over its matching legacy entry. An empty device audience or domains list uses the corresponding legacy entry when present.
Set the Google machine allowlist in one place, either `settings.googleVmServices` or `runtimeEnvironment.BROKER_VM_SERVICES`.

For Dispatch-integrated sign-in, enable `settings.dispatchSignIn`, set `machineLoginUrl` to the Dispatch machine-login page, and provide `projectAccessUrl` and `projectAccessAudience` for the Dispatch endpoint that checks who may sign in.
Configure Dispatch to accept the broker's projected ServiceAccount token for that audience.

### Airlock

Set `airlock.profiles` to a Cipher profiles document and `airlock.proxyUrl` to the address that callers can reach. Set `airlock.clusterRanges` to the cluster's Service, pod and node ranges. Give the Airlock client namespaces or IP ranges. The Service exposes port 13381 and the NetworkPolicy admits only the configured clients to it. Route that port through the existing front door if clients are outside the cluster.

Supply `airlock.caCertificate` and the name of a Kubernetes TLS Secret in `airlock.existingCaSecret`, or supply `airlock.caPrivateKey` as a Pulumi secret to make the TLS Secret. The broker mounts its certificate and key. The `caConfigMapName` output identifies a ConfigMap containing `ca.crt` for Dispatch. Set `airlock.caConfigNamespace` to Dispatch's namespace when it differs. Configure Dispatch's `brokerUrl`, `brokerProxyUrl` and `brokerCaConfigMap` from the same hostname, proxy address and ConfigMap name, and have the Dispatch resource depend on the broker in a shared stack. `caCertificate` is the public trust root.

Use `runtimeEnvironment` for out-of-component policy settings that the broker accepts. These include GitHub workflow exchange and issue creation, Google VM exchange, person pod and roster rules, service-account minting, session transfers, GitHub App field rules, the Slack KMS key, and private Airlock upstreams.
Keep caller identities, Kubernetes services and projected token audiences in their typed inputs.
`BROKER_SECRETS_SECOND_PREFIX` requires a separate Secret Manager grant. Provision directory, impersonation, KMS, cluster API and private upstream access for integrations that use those services.
Set `BROKER_AZURE_LOGIN_SECRET` to the broker secret name that releases an Azure workload identity token. The component projects a token for Azure's federated exchange audience, and the Azure application must trust this Kubernetes ServiceAccount and issuer.
For an image that implements the optional GitHub write check, set `gitHubWriteCheck.rulesSecretName` to an existing Kubernetes Secret with a `gitleaks.toml` entry and configure Airlock. The broker pod stages this file in a memory volume with owner-only read access. The option supplies the policy file and the executable path to the image's hook.
Set `gitHubWriteCheck.rulesSecretVersion` to the Secret's `metadata.resourceVersion` and apply when its owner rotates the rules so the pod restages the file.
Use `secretMounts` to mount an existing Kubernetes Secret with its own volume `name`, `secretName` and a non-overlapping `path` under `/var/run/secrets/`.
Set `probeCaConfigMap` to the name of a ConfigMap containing `ca.crt` in the broker namespace when the HTTPS probe needs a private trust root.

### NATS authorization callout

Set `nats.urls` to one or more NATS hub addresses. Specify the three Secret Manager versions with `nats.seedVersion`, `nats.issuerSeedVersion` and `nats.xkeySeedVersion`.
The GKE Secret Manager CSI driver mounts them as files. The component can grant the broker access to those specific secrets, or an existing grant owner can retain the grants with `existingWorkloadGrants`.
Each seed accepts a numbered version or `latest`. A change to the configured version rolls the pods. If the contents behind `latest` rotate, restart the broker after the new versions are available.
Set `settings.nats.legionProjects`, `settings.nats.listenerMachineIds`, accepted token audiences and `settings.nats.services` to match the hub's authorization policy. Each service grant uses the broker's existing callout entry format.
For a hub in the same cluster, add an `egressPeers` rule with `peer.namespace`, `peer.podLabels` and the hub's exact TCP `ports`.
The same form admits specific private upstream pods. When the cluster uses a node-local DNS address, add its range to `dnsCidrs`.

#### A broker and a hub in one update

A `gcp:ClusteredNatsHub` with `bucketProvisioning` runs a bucket Job that signs in through this broker, and the hub's update fails if the Job has not signed in within ten minutes.
Pulumi knows every output of the hub, `serviceUrl` and `podSelector` among them, only once the whole hub has started, the Job included.
So a broker that takes an output of the hub, or lists the hub in `dependsOn`, waits for a Job that waits for the broker, and the update fails.
Where one update starts or changes both, give the broker the hub's address and pod labels as text made from the hub's inputs `name`, `namespace` and `serviceName`, and do not list the hub in the broker's `dependsOn`:

```yaml
nats:
  urls:
    - nats://<serviceName>.<namespace>.svc.cluster.local:4222
egressPeers:
  - peer:
      namespace: <namespace>
      podLabels:
        app.kubernetes.io/name: nats
        app.kubernetes.io/instance: <name>
        app.kubernetes.io/component: nats
    ports: [4222]
```

The hub's `serviceUrl` and `podSelector` outputs hold the same values.
Pulumi then starts the broker beside the hub, and the Job signs in once the broker runs with the Job's `buckets` entry.
Put the broker's namespace in the hub's `clientNamespaces`, so that the hub's NetworkPolicy admits the broker.

## Change a policy generation

Roll out an image that supports policy activation with the current profiles and settings intact.
Wait until every serving pod runs that image before preparing a higher generation.
Each pod mounts its process lock directory in the broker container.
The directory survives container restarts within that pod, so a restarted broker can prove that its predecessor exited.
The five-second pre-stop hook gives the Service's endpoint updates time to reach the routing layer before SIGTERM. The broker then uses the same five-second request drain as the AWS deployment.
The termination grace period includes both intervals. It is 105 seconds, or 125 seconds with the NATS callout.
Leave retiring pods their full grace period so they can remove their registrations.

1. Keep the active profiles and policy settings in place.
   Use `airlock.profiles` with Airlock or `profiles` for a workload-only broker that has an active profiles file.
   Add `policyActivation.candidateProfilesSecretVersion` with a numbered Secret Manager version such as `projects/PROJECT/secrets/PROFILES/versions/NUMBER`.
   Set `policyActivation.candidateSettingsSecretVersion` when the candidate needs a separate policy settings JSON file.
   To turn browser sign-in on, leave `signIn` unset and put its usual issuer, client ID, domain and numbered secret version under `policyActivation.candidateSignIn`.
   Set optional `deviceAudience`, `workspaceDomains` and `sessionSeconds` in that same object.
   The component's Google machine audience and allowlist also configure machine identity for the serving generation.
   Set `BROKER_SIGNIN` to `""` in the candidate settings file. The serving generation keeps `BROKER_SIGNIN=off`.
   To turn sign-in off, keep `signIn` in place for the serving pods and set `BROKER_SIGNIN` to `"off"` in the candidate settings file.
   If Airlock uses a mounted intermediate and the candidate changes its hosts, set `policyActivation.candidateAirlockCa.certificateSecretVersion` and `.keySecretVersion`.
   Issue that intermediate for the candidate's hosts under the same trust root and leave the current Airlock authority in place.
   Leave `policyActivation.requestSecretVersion` unset and apply to prepare the candidate while serving the current generation.

2. Use `envoy-broker policy-addresses --json` to read the origins and prepared policy identities from the broker database.
   Use `envoy-broker policy-config settings` and `policy-config descriptor --settings-json` from the deployed image to check the candidate configuration against the settings you will apply after activation.
   Match the exact profiles bytes and the authorization settings too.
   Set `request_version` to `1` and give `request_id` a value you can reuse for retries of the same request.
   Set `generation` to the candidate's decimal generation as a string, `profile_file_digest` and `configuration_digest` to its digests, and `addresses` to the list of recorded origins.
   Put `repository`, `commit`, `workflow_run` and `attempt` in `apply` as strings.
   Require `prepared: true` before publishing the request.
   Publish the request as a numbered version and set `policyActivation.requestSecretVersion` in the next apply, leaving the active and candidate versions in place.
   Read the receipt and confirm that all processes serve the committed generation.

   ```sh
   kubectl -n "$broker_ns" exec "deployment/$broker_deployment" -c envoy-broker -- \
     envoy-broker policy-addresses --json
   kubectl -n "$broker_ns" exec -i "deployment/$broker_deployment" -c envoy-broker -- \
     envoy-broker policy-addresses --json --prepared-for /dev/stdin < activation-request.json
   ```

   After applying the request version:

   ```sh
   kubectl -n "$broker_ns" exec -i "deployment/$broker_deployment" -c envoy-broker -- \
     envoy-broker policy-activation --request-file /dev/stdin < activation-request.json
   kubectl -n "$broker_ns" exec -i "deployment/$broker_deployment" -c envoy-broker -- \
     envoy-broker policy-addresses --json --served /dev/stdin < activation-request.json
   ```

3. In the next apply, set `airlock.profiles` or `profiles` to the exact committed bytes and set the ordinary component inputs to the committed configuration.
   When enabling browser sign-in, move the candidate sign-in object to `signIn`.
   When disabling it, remove `signIn` and the three legacy sign-in entries from `runtimeEnvironment` if present.
   When promoting a candidate Airlock pair, point the existing `airlock` inputs at the committed certificate and key.
   Remove `policyActivation` in that apply.
   Keep the source versions available until every pod from the rollout has stopped.

If you need to restore a staged deployment after promotion, reapply its Pulumi inputs to restore the mounts and grants, using the rules for the committed generation.

The GKE Container Storage Interface (CSI) driver reads each numbered version through a `SecretProviderClass` and mounts it read-only in the broker.
A changed version input rolls the pods.
Use a separate secret for each file when the component manages the grants, so the grant for one file can be removed independently.
With `existingWorkloadGrants`, the grant owner supplies `roles/secretmanager.secretAccessor` for each referenced secret.
The Google component's Airlock inputs use mounted certificates and keys. Deployments using Certificate Authority Service pools configure their separate pool settings directly in the broker runtime.
Keep the profile, settings and request files in the deployment's private configuration store.
Use the broker operating guide for the policy settings format, the allowed changes between applies, and the rules for rolling back. [Ordering a profiles change](../../../../docs/site/src/content/docs/broker/operate.md#ordering-a-profiles-change)

## Exercise the deployment

Run these steps only on the isolated trial stack.
Confirm that the notification channel receives alerts and use the same cluster, region and broker names as in the setup above.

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

From the enrolled pod, request it with `env AGENT_SECRETS_KEY_DIR="$trial_key_dir" agent-secrets request TRIAL_APPROVAL --reason 'Trial approval' --json`.
Expect exit 75 and a pending request.
Open the response's `approve_url` in a browser and sign in as a member of the configured Workspace.
Confirm that the page displays the trial request.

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

Cloud Monitoring counts unservable secrets and profiles per replica and scrape. It alerts when any count reaches one in a rolling minute. Across the private API and Airlock, it alerts at 21 general refusals or 21 answers reporting a pending approval within 15 minutes, and at six failed answers within five minutes. The general count excludes answers reporting a pending approval and invalid proxy credentials. Separate policies track the independent HTTPS probe, its absence and policy age.

## Read a backup back

Use a trial source instance and a separate empty restore target in the same project.
Before the next automated backup starts, create a broker enrollment and record the UUID printed by the trial client as `trial_enrollment`.

```sh
source_instance=$(pulumi stack output databaseInstanceName)
restore_instance=trial-broker-restore
gcloud sql instances create "$restore_instance" --project "$trial_project" --region "$trial_region" \
  --database-version POSTGRES_18 --edition enterprise --tier db-custom-2-7680 \
  --network "projects/$trial_project/global/networks/$trial_vpc" --no-assign-ip \
  --no-backup --no-deletion-protection
```

The `database backup failed or was skipped` alert follows the Cloud SQL System Event audit log for terminal `STATUS_FAILED` and `STATUS_SKIPPED` windows.
The `scheduled database backup missing` alert uses a Kubernetes CronJob that lists backup runs on the configured instance every five minutes.
Use a broker image that contains `envoy-infra cloudsql-backup-probe`.
The probe checks for an `AUTOMATED` run with status `SUCCESSFUL` and an end time in the last 24 hours.
It can report a missing backup from five hours after `database.backupStartTime` until the next window starts, after reading every page.
It logs `unknown` with the failing stage if it cannot complete the read.
The `database backup probe unavailable` alert fires when the probe has logged no complete reading in 15 minutes and that condition lasts another 10 minutes.
Use the CronJob's pod logs to distinguish repeated `unknown` results from a probe that stopped reporting.

The probe uses a dedicated Kubernetes ServiceAccount and GKE Workload Identity Federation.
Allow the probe to reach cluster DNS and the GKE metadata server, and to reach `sqladmin.googleapis.com` over HTTPS.
The probe's custom role in `database.project` contains only `cloudsql.backupRuns.list`.
The binding lets the probe list backups on the configured instance. Listing a sibling or all instances, or reading a backup by ID, requires a different grant.
With `existingWorkloadGrants`, the bootstrap owner creates the role and binds it to the probe ServiceAccount.
Use the following Identity and Access Management (IAM) condition with the configured database project and instance names.

```cel
resource.service == "sqladmin.googleapis.com" &&
resource.type == "sqladmin.googleapis.com/Instance" &&
resource.name == "projects/DATABASE_PROJECT/instances/INSTANCE"
```

The default ServiceAccount name is `<component>-backup-probe-service-account`. Use `names.backupProbeServiceAccount` to preserve an existing name.
The name-based principal in the cluster's workload identity pool ends in `/subject/ns/NAMESPACE/sa/SERVICE_ACCOUNT`.
Set `backup_probe_service_account` to the probe ServiceAccount's name.
When `workloadPrincipalByUid` is set, read the account's UID with `kubectl get serviceaccount -n "$broker_ns" "$backup_probe_service_account" -o jsonpath='{.metadata.uid}'` after the account exists.
Use that UID in the `kubernetes.serviceaccount.uid` principal in the cluster's workload identity pool.
If the component creates the account before the external grant is ready, expect `unknown` until the grant takes effect. Confirm a complete reading before relying on the missing-backup alert.

For a referenced instance, set `database.backupStartTime` to its existing UTC backup schedule to enable backup monitoring. The instance owner manages the backups.
If `database.project` differs from `project`, add the database project to the broker project's Cloud Monitoring metrics scope for the terminal System Event alert. [Cloud Monitoring metrics scopes](https://docs.cloud.google.com/monitoring/settings#concept-scope)

For the live missing-backup control, disable automated backups on the disposable source instance after observing a successful run.
Leave backups disabled until the last success is more than 24 hours old and the five-hour gate is open.
Check that the probe reports `missing` and that the missing-backup alert opens.

```sh
gcloud sql instances patch "$source_instance" --project "$trial_project" \
  --no-enable-point-in-time-recovery --no-backup
```

After the expected incident, reapply the trial's Pulumi configuration with `pulumi up --refresh` to restore its original backup schedule and point-in-time recovery.
Observe a successful automated run for the source instance in the Cloud SQL backup inventory after reapplying.
Select a run whose start time is after the enrollment was created and whose status is `SUCCESSFUL`. [Cloud SQL backup inventory](https://docs.cloud.google.com/sql/docs/postgres/admin-api/rest/v1/backupRuns/list)

```sh
gcloud sql backups list --instance "$source_instance" --project "$trial_project" \
  --format 'table(id,type,status,startTime,endTime)'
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

Require one matching enrollment and the same nonzero migration count on the source and target.
The count alone could come from a freshly initialized database.
Record the source backup ID, the target instance name and both readings.

## Remove the trial

Run cleanup only against the isolated trial stack and record the protected resources and their cloud IDs before changing protection.
In the trial program set `database.deletionPolicy` to `DELETE` and `database.deletionProtection` to `false`.
Check that the preview updates only the deletion settings before applying it.

```sh
pulumi stack --show-urns
trial_key_resource=$(pulumi stack output keyName)
trial_kms_key=${trial_key_resource##*/}
trial_keyring_path=${trial_key_resource%/cryptoKeys/*}
trial_keyring=${trial_keyring_path##*/}
pulumi preview --diff
pulumi up
```

Delete the synthetic Secret Manager entries and the separate restore target before deleting the trial source instance or its encryption grants.
Use the exact IDs from `agent-secrets secret show` for the entries you created.

```sh
demo_secret_resource=$(env AGENT_SECRETS_URL="https://$broker_host" \
  agent-secrets secret show DEMO_TOKEN --json | jq -er .secret_name)
demo_secret_id=${demo_secret_resource##*/}
gcloud secrets delete "$demo_secret_id" --project "$trial_project"
gcloud sql instances delete "$restore_instance" --project "$trial_project"
```

If you created a human-approval fixture or a sign-in Secret Manager entry for this trial, delete each by its exact ID as well.
Delete the trial web OAuth client in Google Cloud and remove its local downloaded credential file.
For each protected child of the trial broker, use its exact URN from `pulumi stack --show-urns` in `pulumi state unprotect "$trial_resource_urn"`.
That list includes the Cloud SQL instance, database, login, generated password, Kubernetes ServiceAccount and managed namespace, KMS key and key ring, the Secret Manager agent's grant on the key, and the Airlock CA Secret if the component created it.
Preview the destroy and confirm it targets only the trial.
Delete the namespace after the stack so the provider can still read and remove namespaced children.

```sh
pulumi destroy --preview-only
pulumi destroy
pulumi stack rm broker-trial
gcloud beta monitoring channels delete "$trial_channel" --project "$trial_project"
gcloud dns record-sets delete "$broker_host." --zone "$trial_dns_zone" \
  --type A --project "$trial_dns_project"
kubectl delete namespace "$broker_ns" --wait
helm uninstall traefik --namespace traefik --wait
gcloud container clusters delete "$trial_cluster" --location "$trial_location" --project "$trial_project"
gcloud services vpc-peerings delete --service servicenetworking.googleapis.com \
  --network "$trial_vpc" --project "$trial_project"
gcloud compute addresses delete "$trial_sql_range" --global --project "$trial_project"
gcloud compute networks subnets delete "$trial_subnet" --region "$trial_region" --project "$trial_project"
gcloud compute networks delete "$trial_vpc" --project "$trial_project"
gcloud projects remove-iam-policy-binding "$trial_project" \
  --member "serviceAccount:$trial_node_email" --role roles/container.defaultNodeServiceAccount
gcloud iam service-accounts delete "$trial_node_email" --project "$trial_project"
```

Service Networking can retain the producer-side connection for a period after Cloud SQL deletion.
If the peering deletion reports resources still in use, verify that both SQL instances are gone and wait for Google to release the connection before deleting the network.
Record what remains using the IDs and names saved before the destroy.
The component retains the Cloud KMS key, its key ring and the Secret Manager service agent's grant on the key. It retains a component-owned namespace as well.
List their versions and, when retiring a key used only for this trial, schedule destruction of those versions by exact ID.

```sh
gcloud sql instances list --project "$trial_project"
gcloud container clusters list --project "$trial_project"
gcloud compute forwarding-rules list --project "$trial_project"
gcloud compute networks list --project "$trial_project"
gcloud secrets list --project "$trial_project" --filter 'name:trial-agent-'
gcloud kms keys versions list --location global --keyring "$trial_keyring" \
  --key "$trial_kms_key" --project "$trial_project"
# Run once for each trial version you are retiring.
gcloud kms keys versions destroy "$trial_key_version" --location global --keyring "$trial_keyring" \
  --key "$trial_kms_key" --project "$trial_project"
```

## Preview an existing installation

Export the source checkpoint without revealing secrets. Keep the source Pulumi project, stack and providers when testing the change in a copy of that checkpoint. For each child the component will own, supply its previous root-level logical name or full Pulumi URN in `adopt`. Use the full URN when the old resource had a component parent. Separately set the existing physical names and the settings that identify the resource at the cloud provider. Keep external Cloud SQL instances, certificate publishers, ingress routes and bootstrap grants in their owning programs.

Use `names` for physical Kubernetes names.
The keys include `serviceAccount`, `deployment`, `service`, `ingress`, `ingressPolicy`, `egressPolicy`, `availabilityBudget`, `certificate`, `tlsConfig`, `databaseSecret`, `signInClass`, `exchangeAccountsClass`, `natsClass`, `policyActivationClass`, `airlockProfiles`, `airlockCA`, `airlockPublicCA`, `probe` and `podMonitoring`.
Use `backupFailures`, `backupSuccesses`, `httpsProbeFailures` and `httpsProbeRuns` to keep a log metric's existing physical name.
The same keys identify child aliases. Other alias keys include `namespace`, `databaseInstance`, `database`, `databaseUser`, `databasePassword`, `keyRing`, `key`, `secretManagerAgent`, `secretManagerKeyGrant`, `secretViewer`, `secretAccessor`, `signInGrant`, `exchangeAccountsGrant`, `natsSeedGrant`, `natsIssuerSeedGrant`, `natsXkeySeedGrant`, `sqlClient` and the `alert-` keys such as `alert-backup-missing`.
The policy rollout grant aliases are `candidateProfilesGrant`, `candidateSettingsGrant`, `policyActivationRequestGrant`, `candidateAirlockCertificateGrant` and `candidateAirlockKeyGrant`.
Set `existingWorkloadGrants` when a bootstrap program owns the IAM grants.
Use `workloadPrincipalByUid` when the grants identify a Kubernetes ServiceAccount by UID.

### Keep existing load balancers and exchange accounts

Set `existingService: true` with `podTlsImage` when the existing Kubernetes Services and Google Kubernetes Engine ServiceAttachments remain in their own program.
Use `names.deployment` to preserve the `app` selector those Services already target.
Keep the same Service names, selectors, ports, load balancer class and attachment IDs in that program.
Keep the producer subnets, load balancer health checks, and consumer endpoints and DNS in their current programs.

Enter the producer's Private Service Connect network address translation ranges in `podTlsProxyProtocolCidrs` when the attachment sends PROXY protocol.
The pod's HTTPS listener on 8443 uses the source address supplied by those producers and overwrites the HTTP forwarding header.
Addresses in `ingressCidrs` can connect to the HTTPS listener under the NetworkPolicy, and only `podTlsProxyProtocolCidrs` are trusted to supply the source address.
With Airlock configured, the sidecar accepts connections from `podTlsProxyProtocolCidrs` on port 13381, strips the PROXY protocol preamble and passes the HTTP CONNECT request to the broker's loopback proxy.
Use an NGINX image with the HTTP real IP and stream modules built in for this setup.

Set `trustedProxy.namespace` and `trustedProxy.podLabels` when an existing tailnet front door must pass its original client address to the broker.
The component admits only pods matching both selectors to the separate TLS listener on port 8444.
Keep Kubernetes network policy enforcement enabled and ensure that other policies for the broker's pods do not open this port to additional peers.
Restrict who can run pods with the front door's labels in its namespace. The front door must replace `X-Forwarded-For` with the authenticated transport's single client address.
If the front door's Service stays external, preserve its port 8444 mapping to pod port 8444. The ordinary TLS listener continues to derive the address from the connection or its declared PROXY protocol peer.

Set `edge.url`, `edge.machineLoginUrl` and `edge.ingressCidrs` to preserve a separate public OAuth edge behind its existing trusted load balancer.
The edge uses HTTPS on pod port 13383 and the same Kubernetes TLS Secret as the HTTPS listener.
The certificate must cover the edge hostname as the edge producer sees it.
The edge sidecar allows only `edge.ingressCidrs` and preserves the `X-Forwarded-For` line set by the public load balancer.
Configure the load balancer to append the client and load balancer addresses as the final two entries of that line before forwarding to the pod.
Use `signIn` and the main `machineLoginUrl` alongside the edge settings.

Set `exchangeAccountsSecretVersion` to `projects/PROJECT/secrets/SECRET/versions/NUMBER` to read `BROKER_EXCHANGE_ACCOUNTS` from a mounted file at startup.
Keep `settings.exchange.audience` and any configured issuers, read accounts or job accounts.
Supply the regular exchange accounts in the file and omit `settings.exchange.accounts`.
The file uses Cipher's existing `BROKER_EXCHANGE_ACCOUNTS` entry format.
Keep the Secret Manager secret and its numbered versions with the program that publishes the file.
The component manages the Kubernetes `SecretProviderClass` and the CSI volume that reads the selected version.
To adopt a class from the source program, set `names.exchangeAccountsClass` and `adopt.exchangeAccountsClass` and remove its old declaration in the same preview.
Set `existingWorkloadGrants` when the grant owner already gives the broker `roles/secretmanager.secretAccessor` on that secret. Otherwise the component adds that grant on the referenced secret.
Changing the version changes the pod template and rolls the broker to read the new file.

### Preserve database and key state

If the Cloud SQL instance stays in its source stack, set `database.existingInstance` and `database.privateAddress`, and set `database.project` and `database.region` when they differ from the broker.
Use aliases to take over the database, login, generated password and URL Secret while referencing the existing instance.
If another program continues to own those resources, set `database.existingUrlSecret` to the Kubernetes Secret whose `BROKER_DATABASE_URL` points to the pod's loopback SQL proxy on port 5432.
Pass that Secret's `metadata.resourceVersion` or a rotation identifier as `database.existingUrlSecretVersion` and apply each time the owner rotates it.
The component copies the version into the pod template without reading the external Secret.
If the Secret rotates outside Pulumi without a version input, run `kubectl -n "$broker_ns" rollout restart "deployment/$broker_deployment"` after updating the Secret and the database login.
For a component-owned URL Secret, changing the generated URL changes a pod-template digest and rolls the pods.
Use `existingKmsKey` when the global Cloud KMS key stays in a different program.

When moving a managed Cloud SQL instance, match its instance name, PostgreSQL version, tier, edition, availability type, VPC, allocated IP range and any regional customer-managed encryption key. Keep `kmsKeyRingName` and `kmsKeyName` and the previous child URNs when the secret key moves with the component. Aliases match resources in the current checkpoint. To move state between stacks, first prepare the target checkpoint using Pulumi state operations in the trial and confirm each target resource ID before previewing.

```sh
pulumi stack export --file before.json
pulumi preview --refresh --diff
```

At the trial checkpoint, run the unchanged program once to establish the target population. Then remove the old declarations for the adopted children, add this component in the same program and run `pulumi preview --diff --json` against that same checkpoint. Review the exact resource URNs and operation of each Cloud SQL instance, database, login, random password and KMS key. Require zero replacements or deletes and no duplicate object creates under a physical name that already exists. An empty preview or a preview of another stack is no evidence of adoption. For a control, omit one alias for a child that changes parent and verify that the preview offers a create and a delete or a protection failure. Restore the alias and preview again. The production owner runs the eventual production preview.
