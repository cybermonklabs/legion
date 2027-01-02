# envoy-infra

## Deployment components

| Component | What it deploys |
| --- | --- |
| <a name="hostlistener"></a>`host:Listener` | A listener on a Docker host. |
| <a name="the-aws-components"></a>`aws:NatsService` | Three NATS JetStream servers on Amazon ECS Fargate, with Cloud Map, Tailscale, CloudWatch alarms, and an optional TLS WebSocket endpoint. |
| `aws:WebhookListener` | The webhook listener on Fargate, with a load balancer target and alarms. |
| `aws:WebhookIntake` | A public webhook receiver on Fargate, three SQS queues, and alerts. |
| <a name="awsdispatch"></a>`aws:Dispatch` | Dispatch on Fargate, with PostgreSQL, object storage, and backups. See [database role setup](docs/gcp-dispatch-inputs.md#database-roles-on-an-instance-of-your-own). |
| <a name="awssecretsbroker"></a>`aws:SecretsBroker` | The secrets broker on Fargate, with Aurora PostgreSQL and nightly dumps. |
| <a name="awsreadservice"></a>`aws:ReadService` | Envoy's [read service](../cmd/catchup/README.md) on Fargate, with an alarm. See [how to deploy it](#deploy-the-read-service-on-aws). |
| <a name="awsfanout"></a>`aws:Fanout` | Envoy's [fan-out](../cmd/fanout/README.md) on Fargate, with an alarm. See [how to deploy it](#deploy-fan-out-on-aws). |
| <a name="awsroleservice"></a>`aws:RoleService` | Envoy's [role service](../cmd/role-service/README.md) on Fargate, with an alarm. |
| <a name="awsenvoylogin"></a>`aws:EnvoyLogin` | `envoy-login`, which answers the sign-ins at a hub, on Fargate, with alarms. See [how to deploy it](#deploy-the-hubs-login-on-aws). |
| <a name="awseventstore"></a>`aws:EventStore` | ClickHouse and its event reader on one Amazon EC2 instance, with a retained disk. |
| `gcp:NatsHub` | NATS with JetStream on one Google Cloud virtual machine on a tailnet. |
| <a name="gcpclusterednatshub"></a>`gcp:ClusteredNatsHub` | Three NATS servers on Google Kubernetes Engine (GKE), with an optional session listener and tailnet entry. |
| `gcp:WebhookIntake` | A public webhook receiver on Cloud Run, three Pub/Sub topics with pull subscriptions, and alerts. |
| <a name="gcpdispatch"></a>[`gcp:Dispatch`](docs/gcp-dispatch-inputs.md) | Dispatch on GKE with Cloud SQL. Configure [inputs](docs/gcp-dispatch-inputs.md#inputs) and [database roles](docs/gcp-dispatch-inputs.md#database-roles-on-an-instance-of-your-own). |
| <a name="gcpeventstore"></a>`gcp:EventStore` | ClickHouse and its event reader on GKE, with optional replication and Cloud Storage backups. |
| <a name="gcpfanout"></a>`gcp:Fanout` | Envoy's [fan-out](../cmd/fanout/README.md) on GKE, which copies each message of the log into the mailboxes of its sessions. See [how to deploy it](#deploy-fan-out). |

Component names use the `envoy-infra:` prefix in Pulumi, for example `envoy-infra:gcp:Dispatch`.
The AWS and Google hubs build static users from the same topology grants.
Set `protectedConsumers {projects, listenerMachineIds}` for a generated static listener or daemon grant.

## Commands and runbooks

- <a name="envoy-infra-buckets"></a>[`envoy-infra buckets`](docs/buckets.md): create copied key-value buckets, diagnose missing buckets, and prepare a restore. See also [break-glass creation](docs/buckets.md#until-the-cutover-create---break-glass).
- <a name="envoy-infra-topology"></a>`envoy-infra topology`: list, check and apply declared JetStream stores and consumers.
  Pass `--set one` where the deployment has a single set of NATS servers. Without it, a run leaves out the stores that belong on the native servers of a deployment with two sets.
- `envoy-infra routes`: check a clustered hub's routes after an authorization change.
- `envoy-infra barrier-read` and `step-read`: check a clustered hub stack with a census that they start, before a barrier capture or a layout step.
- [`envoy-infra accounts-compare`](docs/nats-hub.md#the-comparison-in-a-deploy): compare the accounts that each server of a clustered hub runs with those of the hub's file, in the Job that a deploy starts.
- [`//packages/envoy/infra/serversbuild:serversbuild_natslive`](docs/nats-hub.md#the-comparison-on-another-build-of-nats-server): show that this comparison holds on a build of nats-server, before the hub's servers run it.
- `envoy-infra census read`: start one UID-fenced census and report a reading or a no-reading reason.
  The `envoy-infra:index:CensusGate` resource refuses an envelope with a field that its release does not know, so take this command and the provider from one release.
  Every command outcome exits zero, including a refused read and a failed stdout write.
  An exit of zero is not a usable reading.
  A gate protects only a resource that depends on it (`dependsOn`): with `--continue-on-error`, an update whose gate is refused still applies each resource that does not.
- [`envoy-infra census readers`](#census-readers): name each reader whose deliveries a store of the hub takes, before a NATS server build refuses such readers.
- [`envoy-infra fanout sign`](#a-lost-message-stops-fan-out): find out which NATS servers still hold a message that fan-out found lost, and let fan-out go on once all of them show it.
- <a name="envoy-infra-render"></a>`envoy-infra render`: print AWS startup scripts, listener environment or metric filters without Pulumi.

## Install

### Start the message server, listener and Dispatch in one update

On Amazon, define `aws:NatsService` with `authorization`.
Supply a comment in `configHeader` and a writable `configPath`, such as `/tmp/nats-server.conf`.
Use digest-pinned NATS and Tailscale images and configure the Tailscale OAuth client's secret ARN and tags.
Both images need `/bin/busybox` with `flock` for the startup lock and `wget` for health checks.
The three members use one AWS Secrets Manager secret for route authentication.
Set `routePasswordSecretArn` to its ARN and use a distinct random password of at least 32 URL-safe characters.
If the stack writes the secret, pass the `SecretVersion` resource's `secretArn` output.
Rotate the route password in a maintenance window. Update the shared secret and force a new ECS deployment for each of the three member services before waiting for any service to become healthy.
Each member reads the password at startup and uses it in both directions. Members with different versions cannot connect, so expect a temporary loss of quorum.
Keep the original version available for rollback. To restore it, set it as the current version and redeploy all three together.
Put the message servers, listener and Dispatch in the same Virtual Private Cloud (VPC) and allow their task groups to reach port 4222.
Give each caller its own NATS identity.
Prefer the generated `listenerMachineId`, `dispatchMachineId`, `daemon` and `clickHouse` grants over handwritten rules for seeded users.
Give a seeded listener that receives GitHub webhooks `listenerMachineId` with `githubWebhook: true`.
The [NATS grant guide](docs/nats-hub.md#the-hubs-users) describes the available grants and the protected subjects each custom grant must deny.
For a broker-backed hub, configure the broker's callout in `authorization.callout` and pass `natsAudience` to the listener.
Run `aws iam enable-outbound-web-identity-federation` once in the AWS account that owns the task role before starting a token-backed listener. [AWS IAM outbound identity federation](https://docs.aws.amazon.com/IAM/latest/APIReference/API_EnableOutboundWebIdentityFederation.html)
`envoy-infra aws-role-token` requests up to one hour and starts refreshing with 12 minutes left. It requests a shorter token if the current task-role session cannot cover the full hour.
Register `webhook-listener/<machineId>/*` for a listener that receives GitHub webhooks, or `listener/<machineId>/*` for other listeners, with the exact AWS Identity and Access Management (IAM) task role ARN.
Set the broker's `BROKER_NATS_AWS_AUDIENCE` to `natsAudience`, and its `BROKER_AWS_OIDC_ISSUER` to the account's issuer, which `aws iam get-outbound-web-identity-federation-info` prints.
An entry admits every task that runs as the role, because the token names the role and not the task.
To shut a role out, take its entries out of `BROKER_NATS_SERVICES` and restart the broker.
Its open connections end with their logins: 10 to 15 minutes after each login began, or sooner where its token ends sooner.
To shut out the tokens that a role already has, end the role as the broker's guide says, and replace its tasks.
A role whose name or path holds `=` cannot stand in `BROKER_NATS_SERVICES`, and the broker refuses to start with one.
The listener sends its token to a `nats://` address in the clear, so use such an address only on a network that you trust.
No test has signed in with a token that AWS made.
Before a stack depends on this way, start one listener with it on your account and check that it connects.
Give that listener's role a path, such as `/envoy/`, since AWS's pages do not say that a token names the role with its path.
A supplied `taskRoleArn` needs `sts:GetWebIdentityToken` for the configured audience. Allow `sts:DurationSeconds` up to `3600` with `NumericLessThanEquals`, set `sts:SigningAlgorithm` to `RS256`, and set `sts:SubjectMode` to `AWSIdentity`.
For a seeded listener, set `seedSecretArn` and omit `natsAudience`.
When `privateProjects` and `authorization.heldRender` are off, register the public key of a dedicated bucket operator with the [bucket grant](docs/buckets.md#the-bucket-operators-grant).
Pass the bucket operator's secret ARN in `aws:WebhookListener.bucketsSeedSecretArn`.
This one-off job has its own identity, including when the listener uses a token.
On a private-project or held hub, omit `bucketsSeedSecretArn` and make the copied buckets first with the [authorized operator procedure](docs/buckets.md#first-deployment-replacement-and-restore).
When the same update creates the secrets, pass each `SecretVersion` resource's `secretArn` output so the task waits for the value.
Give the listener the explicit `aws` and `command` providers.
Set `natsServiceArn` and `natsTaskDefinitionArn` from the message server's `serviceArn` and `taskDefinitionArn` outputs.
Pass `internalUrls` as `natsUrls`.
The hub defaults to three servers. Set `natsReplicas: 3` on the listener for a new cluster so its notification stream and copied buckets keep three copies.
The listener defaults to one copy for existing standalone deployments. Its connection addresses can include aliases and failover addresses, so they do not determine the copy count.
Pin the listener image by digest.
Run Pulumi on a machine with Bash, the AWS CLI, and standard shell utilities.
The AWS CLI uses its own credentials. It needs `ecs:DescribeServices`, `ecs:ListTasks`, `ecs:DescribeTasks`, `ecs:RunTask`, and `iam:PassRole` for the services and roles involved.
Give the AWS CLI credentials enough lifetime for the bucket provisioning command, which can take up to 115 minutes.
The command waits up to 100 minutes for the current NATS task definition to have a healthy primary deployment in Amazon Elastic Container Service (ECS).
The provisioning task connects to the first address in `natsUrls`.
The listener's one-off task creates missing copied buckets at the listener's replica count before its service starts.
The update fails before starting the listener if an existing bucket has a different replica count or configuration.
Use the hub's `topology` input to provision selected declared stores such as the CI event stream.
Give that job the explicit `command` provider and list the desired stores in `topology.stores`.
For fan-out, list `ENVOY_MAILBOXES`, `KV_envoy_fanout`, `KV_envoy_fanout_liveness`, `KV_envoy_private_projects` and `KV_envoy_session_records` there.
The job runs with `--set one`, so it also makes the readers of those stores, and fan-out's readers of the log where the log stands.
On a new hub the listener makes the log after this job, and fan-out makes no reader itself.
So run the job again once the log stands, with `pulumi up --replace '<urn>'`.
The quotes keep the shell from taking the `$command` in it for a variable.
The `<urn>` is that of the command whose name ends in `-topology-apply`, which `pulumi stack --show-urns` shows.
Set `topology.image` to a digest-pinned Envoy image that includes `envoy-infra`.
Use `topology.seedSecretArn` or the pair `topology.natsAudience` and `topology.taskRoleArn`.
Use the token option when both `authorization.callout` and `authorization.streamsOperatorMade` are set. Those settings remove stream creation from static users.
With `authorization.heldRender`, configure `authorization.callout` and use the token option because the static topology user loses its JetStream access.
The task role needs the matching AWS role-token policy and the broker's `topology` grant.
The topology grant covers the stores listed by `envoy-infra topology list --json --set one`, and the update of `ENVOY_NOTIFICATIONS`.
Use the dedicated bucket operator for the copied listener buckets.

Give `aws:Dispatch` the NATS address and a separate Secrets Manager seed in `natsSeedSecretArn`.
Use the `SecretVersion` resource's `secretArn` output if this update creates the Dispatch seed.
Set the listener's `internalUrl` as Dispatch's `envoyUrl` and pass the listener component in Dispatch's Pulumi `dependsOn` option.
The listener creates the `ENVOY_NOTIFICATIONS` stream that Dispatch needs to start.
For a database with ownerless projects, set `projectOwnerFallback` to the lowercase email of a full member.

To keep roles and their messages in the role service, add `aws:RoleService` on a broker-backed hub, and follow [its move](../cmd/role-service/README.md#move-to-the-role-service-and-back).
Register both of its entries, `role-service/-/*` and `role-storage/-/*`, with its task role's ARN before you deploy it.
The broker needs a release that takes AWS roles there, with `BROKER_AWS_OIDC_ISSUER` set and `BROKER_NATS_AWS_AUDIENCE` equal to `natsAudience`: an older one does not start with such an entry.
As for a listener with `natsAudience`, outbound web identity federation has to be on in the AWS account.
The role is called `<namePrefix><component name>-task-role` under `iamPath`, so its ARN is known before the role exists.
Make the service's nine stores before the component, since the hub's `topology` input does not make them in this release.
Without them no task gets healthy, and the update fails.
If the listener limits its senders, give the component the same `senderMessagesPerMinute` and `senderMessageBurst`.

On Google, give `gcp:ClusteredNatsHub` a `listener` and set `bucketProvisioning.seedSecretName` and `bucketProvisioning.seedSecretKey` to a Kubernetes Secret in the hub's namespace.
Register that seed's public key with the same [bucket grant](docs/buckets.md#the-bucket-operators-grant).
Omit `bucketProvisioning` during `heldRender` and when both `streamsOperatorMade` and `authCallout` are enabled. These modes remove permissions the Job needs.
A hub with `accountLayout` takes neither `bucketProvisioning` nor `listener`: both run before [`AccountGate`](docs/nats-hub.md#the-comparison-in-a-deploy) can compare the accounts of the hub's servers.
The static bucket grant is for hubs without `privateProjects`.
For a private-project hub, follow the [operator procedure for a first deployment](docs/buckets.md#first-deployment-replacement-and-restore) before starting the listener.
Include the Dispatch namespace in the hub's `clientNamespaces`.
If the stack creates the Secret, make the hub depend on it.
The hub runs the bucket creation Job after its three message servers are ready and before its listener starts.
On an existing hub, the Job can retry for up to ten minutes while the running servers reload the operator's grant.
For in-cluster Dispatch, set `natsInCluster: true` and use the hub's `serviceUrl` as `natsUrl`.
Pass the hub component in Dispatch's Pulumi `dependsOn` option so the bucket Job and listener finish starting first.
Set `natsReplicas: 3` and give each listener and Dispatch its own credential.

Use an Envoy image that includes `envoy-infra` for the listener and the provisioning task.
Apply the components and their credentials with one `pulumi up`.
On upgrades, check the preview for replacement of a database, disk or store before applying.
For an existing Amazon JetStream store, retain the original EFS resources and use `natsReplicas: 1` on the message server and listener until the store has a verified cluster migration.
Use the existing stack and component names, Cloud Map identity and AWS provider registration.
If the server had a configured NATS name, keep it with `primaryServerName`.
Pin the NATS, Tailscale and listener images by digest.
Leave `maxFileStoreGb` unset to preserve the singleton's existing server-selected limit.
Before setting a cap, read the `storage` byte count at `http://127.0.0.1:8222/jsz` from inside the current NATS task. Leave room for retained data and growth.
A Fargate task running standalone stops while its replacement loads the same data directory.
A populated standalone JetStream directory requires migration before the cluster can start.
Before the first upgrade, take an on-demand backup of the original data filesystem into a vault that permits your role to restore it.
For later upgrades, verify a completed backup in a vault that permits restores.
Restore to a separate filesystem and verify the data before replacing or mounting any production store.
Before an authorization upgrade, configure credentials for each caller.
Add the required publish denies to custom grants before applying the upgrade. [NATS grant guide](docs/nats-hub.md#the-hubs-users)
Each allow rule on the anonymous fallback must start with a literal subject token.
Keep JetStream administration on authenticated users.

#### Message server settings

`maxFileStoreGb` caps each Amazon member's file store. It defaults to 9 GiB for a cluster. A standalone member with the input unset uses the server's default.
Size an explicit cap for all the stores a member hosts, their current retained bytes and growth.
The AWS hub gives the in-memory JetStream store a one-byte budget so its streams use the file store.
Set `streamMaxBytes` on the listener to bound the notification stream.
Give the hub the same `streamMaxBytes` to validate that bound against its per-member file-store limit.
Set `syncAlways` only on a single-server hub.
The pinned NATS server does not support that setting safely in a cluster.
The NATS data filesystem is protected against deletion and enrolled in AWS Backup.
Before tearing down a disposable stack, verify the exact filesystem and backup resources it owns.

Each Fargate task defaults to 2,048 MiB of memory. The component sets the server's `GOMEMLIMIT` from the task allocation.
The hub sends CloudWatch alarms for unavailable members and server log errors to Amazon Simple Notification Service (SNS).
The JetStream error alarm includes the log message `JetStream file resource limits exceeded for server`.
Set `alarmTopicArn` to use an existing topic.
If you omit it, the hub creates a topic with a protected AWS Key Management Service (KMS) key by default.
The deployment role needs permission to create the alarms, topic and key when the component manages all three.

To inspect the exact script for one AWS member, run `envoy-infra render nats-start-script` with the authorization, header, server arguments, config path and `--member-config`.
The member JSON takes `name` and `primary`. Set `maxFileStoreGb` to inspect a member with an explicit file-store cap.
For a cluster, also give `cluster`, `maxFileStoreGb` and the other members' full Cloud Map names in `routes`.
Use `websocketHost` and `syncAlways` when the corresponding member settings are active.
The startup renderer checks custom publish permissions even when you omit `--member-config`.
The AWS component manages the JetStream store, client port and monitor port.
With `serverArgs`, use the supported JetStream, store directory, server name, client port, monitor port, debug and trace flags.
Keep the store directory under `/data`, retain client port `4222` and monitor port `8222`, and use the component's inputs for cluster settings.
The component exposes no monitor port through its service.
Use the monitor on `127.0.0.1:8222` from inside the NATS task with ECS Exec when `ecsExec` is enabled.
Check the total rendered authorization size against the [ECS task-definition limit](docs/nats-hub.md#the-hubs-users).
For an existing authorization file with `notifications.>` in `publish.allow`, add `notifications.envoy.hold.barrier` and `notifications.envoy.mailbox.hold.barrier` to `publish.deny`.
Use the [NATS grant guide](docs/nats-hub.md#the-hubs-users) to check broader custom rules for the other required denies.

For a TLS WebSocket endpoint in the VPC, configure `websocket` and an AWS Certificate Manager certificate for its hostname.
Point that hostname at the returned `websocketDnsName` and use `websocketUrl` in clients.
The load balancer accepts TLS on 443, and only its security group reaches the servers' WebSocket port.
If the hub takes a caller-owned security group, allow the deployment to read its rules through `ec2:DescribeSecurityGroupRules`.
Keep both the route port 6222 and the WebSocket backend port 8443 closed to clients.
WebSocket clients authenticate through the callout.

`agentSecretsUrl`, `agentSecretsAwsAudience` and `publicUrl` together enable the listener's broker access checks on Amazon.
Use a broker audience distinct from `natsAudience`.
List only the configured webhooks and give each the corresponding secret.
Use the typed webhook inputs for App IDs, CI processing, body budgets and the repository cache.
When `webhooks` lists a provider, supply `targetGroupArn` for your load balancer so the webhook sender can reach the listener.

On Google Kubernetes Engine, enable listener log alarms with `listener.alarms` on `gcp:ClusteredNatsHub`, or `tailnet.listener.alarms` for the listener at the tailnet entry.
On `gcp:Dispatch`, use `listenerAlarms` for its companion listener.
Supply the `project`, `clusterName` and `clusterLocation` from the listener's Cloud Logging resource labels, and pass the explicit Google provider.
Set `notificationChannels` to receive incidents. The metrics count matching entries from the configured cluster and the listener's namespace and deployment.
On the `gcp:NatsHub` virtual machine, use [`listener.alarms`](docs/nats-hub.md#the-vm-listeners-log-alarms) with optional `notificationChannels`.
The Google components expose no webhook signing inputs for these listeners. The webhook refusal policy only receives matching logs from a listener that handles signed webhooks.
Cloud Monitoring evaluates a five-minute sum and uses its PromQL incident closure timing.

### Webhook intake

For a managed receiver on Google Cloud Run or Amazon Fargate, give the component an explicit provider, references to the two signing secrets, and a digest-pinned `envoy-intake-receiver` image from a release that stores events in Pub/Sub or SQS.
When upgrading, pin `image` on Amazon or `receiverImage` on Google to the matching release's receiver digest.
Use different identities for the listener and the resend command.
Use the page destinations for sustained refusals, sustained work-queue backlog and listener crashes.
Send one-hour failure warnings and failed-queue notices to destinations that do not page.

Cloud Run and Fargate receivers load signing secrets at startup.
Update the stored secret and roll out receivers with the new value in the same change window as the sender.
Deploy a new Cloud Run revision or force a new Amazon Elastic Container Service (ECS) deployment.
Receivers still using the old secret return HTTP 401 for deliveries signed with the new value.
The intake refusal alarms exclude those responses.
Redeliver affected deliveries after the rollout. GitHub requires a redelivery request.
The Dispatch webhook redelivery sweep can request redelivery of HTTP 401 failures on its configured GitHub App hook.

For the listener, set `ENVOY_INTAKE_READ_CI`, `ENVOY_INTAKE_READ_OTHER` and `ENVOY_INTAKE_FAILED` from `listenerCi`, `listenerOther` and `failedWrite`.
For `envoy-infra intake resend`, set `ENVOY_INTAKE_QUEUE_CI`, `ENVOY_INTAKE_QUEUE_OTHER` and `ENVOY_INTAKE_FAILED` from `resendCi`, `resendOther` and `failedRead`.
The outputs use topic addresses for writes and subscription addresses for reads on Google.
On Amazon both operations use the queue URL.
The AWS deployer needs `iam:GetRole` on the listener and resend roles to look them up.
On those roles, it also needs `iam:GetRolePolicy`, `iam:PutRolePolicy` and `iam:DeleteRolePolicy` to manage the component's inline queue access policies.
`iamPath` and `namePrefix` set the two receiver IAM roles' paths and names at creation. Later changes to these settings keep those roles' existing identities.
The SQS queue policies restrict receiving, deleting and changing message visibility to the listener on the work queues and to the resend role on the failed queue.
They restrict publishing to the receiver and resend roles on the work queues and to the listener on the failed queue.
For a signing secret encrypted with a customer-managed key, supply its exact key ARN in `githubWebhookSecretKeyArn` or `slackSigningSecretKeyArn`. The key policy must permit the receiver execution role to decrypt through Secrets Manager.
The Amazon backlog alarm adds visible and in-flight messages from CloudWatch for each work queue.
It pages when the sum stays above 1,000 for continuous integration (CI) or above 20 for other events for five consecutive minutes.
The listener's long polls keep empty work queues active. Amazon can take up to 15 minutes to resume these metrics when an empty queue has had no requests for six hours. [Amazon SQS metrics](https://docs.aws.amazon.com/AWSSimpleQueueService/latest/SQSDeveloperGuide/monitoring-using-cloudwatch.html)

The managed Cloud Run receiver keeps at least 84 instances warm and can scale to 100, with up to 100 concurrent requests per instance.
At Oregon (`us-west1`) on-demand request-based rates, 84 idle instances with 1 vCPU and 1 GiB each cost about USD $1,089 per 30-day month before free-tier credits or discounts. [Cloud Run pricing](https://cloud.google.com/run/pricing#services-requests-based-billing)

For a listener running on Google Kubernetes Engine (GKE) with a Cloud Run receiver, set `listenerMember` to its service account's `kubernetes.serviceaccount.uid` principal in the workload identity pool.
Set `listenerCluster`, `listenerLocation`, `listenerNamespace` and `listenerContainer` to scope the listener alarms to its workload.
Set `ENVOY_INTAKE_PUBSUB_REGION` to the Google region the listener uses for both work subscriptions.
Both work subscriptions enable exactly-once delivery, and all listener replicas use the same locational endpoint for pulls, lease changes and acknowledgments.

For a receiver you run on GKE, set `kubernetesReceiver.member` to its workload identity principal and `kubernetesReceiver.container` to its container name in the listener's cluster and namespace.
Set `listenerMember` to the listener's GKE service account principal. Use the service account UID form for GKE accounts.
Use the same principal form for the receiver, listener and resend accounts that are GKE accounts in the component's workload identity pool.
The namespace-and-name form gives the same queue access to a service account with that namespace and name in any cluster of the project.
Cloud Run receiver mode refuses the namespace-and-name form.
Use unique receiver and listener container names in that namespace so Cloud Logging selects their records.
Pass an explicit Google provider.
Omit `receiverImage`, `receiverServiceAccount`, `githubSecret` and `slackSecret` from the component inputs.
In that receiver, set `ENVOY_INTAKE_QUEUE_CI` and `ENVOY_INTAKE_QUEUE_OTHER` from `receiverCi` and `receiverOther`.
The receiver deployment supplies the two signing secrets and its ingress.
The component counts refusals recorded by that container.
Configure the ingress to page on sustained refusals that occur before a request reaches the receiver.

For each Google work subscription, Cloud Monitoring filters `pubsub.googleapis.com/subscription/num_unacked_messages_by_region` by the exact project and subscription.
It takes the minimum in each regional series over 60 seconds (`ALIGN_MIN`) and sums those values for the lane (`REDUCE_SUM`).
It pages when the sum stays above 1,000 for CI or above 20 for other events for 120 seconds.
A missing sample leaves the threshold condition in its current state (`EVALUATION_MISSING_DATA_NO_OP`).
A separate metric-absence policy pages when the backlog measurement for either lane is absent for 300 seconds.

Keep the current webhook entry point until the receiver can store a signed event and the listener can take it from the intended queue.
Preview an existing stack before updating it.
If the preview enables exactly-once delivery on a work subscription with waiting messages, verify that it updates the subscription in place.
Amazon protects the `ci`, `other` and `failed` SQS queues from deletion.
Google protects the `ci`, `other` and `failed` Pub/Sub subscriptions from deletion.
For a planned trial teardown, save the current stack inventory and use `pulumi state unprotect '<urn>'` for each of those resources in the trial before destroying the stack.

### The AWS provider for `aws:NatsService`

#### The consumer contract

Set both the version and the download URL of the corrected provider on the consumer's existing explicit AWS provider registration.
Pass that provider in the component's `providers` option.
Installing an archive or changing the Envoy-infra SDK pin alone does not select an AWS provider for the component.

To move an existing stack, make one update.
In it, the same `aws` provider registration changes only its version and download URL, with no change to its name or configuration, and the component moves to the Envoy-infra release that requires the corrected provider.
Run a preview of that update first, and apply it only when the preview shows no replacement of the Cloud Map service or the ECS service.
The component refuses any other provider version, so an update that moves the component without the provider fails before it changes anything.

Every other resource that uses the same registration moves to the corrected provider too, which is built on the Pulumi AWS release its version starts with.
Nothing here proves that move for those resources: for a registration on a newer AWS provider it can be a downgrade, so read their part of the preview as well.
A separate `aws` provider instance for the component suits a new stack only: moving an existing component's children to another provider instance is a change no proof covers.

## Deploy fan-out

`gcp:Fanout` runs `envoy-fanout` in a cluster that the consumer names with `kubeconfig` or `gkeCluster`, as on `gcp:ClusteredNatsHub`.
It makes a Deployment `<name>-fanout` with its ServiceAccount, and the objects that keep it available, closed to other pods and scraped.

Do these steps in this order:

1. Make the stores that the program reads and writes, since it creates none.
   The listener makes the log, `ENVOY_NOTIFICATIONS`, and `envoy-infra topology apply` makes the others by its `--set`:

   - `today`, the default, makes `envoy_private_projects` and [fan-out's readers of the log](docs/nats-hub.md#the-auth-service).
   - `native` makes the mailboxes, `ENVOY_MAILBOXES`, and `envoy_fanout`, `envoy_fanout_liveness` and `envoy_session_records`.
   - `one` makes all of these, for a deployment with a single set of NATS servers.

   Before the log stands, a run makes no readers of it and ends well all the same, so run it again then.
   That run also [turns on `deny_delete` and `deny_purge`](docs/nats-hub.md#the-auth-service) on the log, for which every slice waits.
2. Add fan-out's namespace to `clientNamespaces` of the hub.
3. Add two entries to `BROKER_NATS_SERVICES` of the auth service, `fanout/-/*=<account>` and `fanout-answer/-/*=<account>`.
   The component's output `serviceAccount` is the `<account>`: `system:serviceaccount:<namespace>:<name>-fanout`.
4. Roll the auth service out.
5. Roll the read service, `envoy-catchup`, out at the release of fan-out's image or a later one.
   It reads what fan-out stores, and refuses a field that it does not know.
   Keep this order at each later release too.
6. Roll the component out.

| Input | Default | What it sets |
| --- | --- | --- |
| `kubeconfig` or `gkeCluster` | One is required | The cluster |
| `namespace`, `name` | Required | Where the objects stand, and the start of their names |
| `image` | Required | An Envoy image by digest that holds `envoy-fanout` |
| `natsUrls` | Required | The NATS servers of the log |
| `nativeNatsUrls` | The servers of the log | The NATS servers of the mailboxes |
| `natsAudience` | Required | The audience of the token that both logins present: the one the auth service accepts |
| `instructionsFrom` | None | The time from which instructions and controls for agents are copied, as RFC 3339. Without it none is |
| `quietCopies` | 1 | How many copies may be open at once for sessions that had none for a while |
| `replicas` | 2 | From 1 to 8, since fan-out has eight slices |
| `cpu`, `memory` | `2`, `8Gi` | What a replica asks for, which is also its limit |
| `metricsNamespaces` | `gmp-system`, `gke-gmp-system` | The namespaces whose pods may scrape a replica |

The Deployment becomes available only once a replica is ready, and `pulumi up` waits for that.
`/readyz` of a replica names what keeps it from being ready.
The [runbook](../alerts/README.md#fan-outs-rules) describes the alerts.

## Deploy the hub's login on AWS

`aws:EnvoyLogin` runs `envoy-login`, the program that answers the sign-ins at a hub with `authCallout`, as a Fargate service in the cluster, the subnets and the security group that the consumer names.
It runs without Cipher, whose API takes no AWS role, and asks a sign-in service about each session's token.
The program signs in to the hub, to the sign-in service and to its database as a task role of its own, which ECS alone can take on and no other task uses.
No release has an `envoy-login` that runs without Cipher yet, so wait with these steps for the entry of the [changelog](../CHANGELOG.md) that names one.

Do them in this order:

1. Run `aws iam enable-outbound-web-identity-federation` once in the AWS account.
   `aws iam get-outbound-web-identity-federation-info` prints the issuer for `awsOidcIssuer`.
2. Make three keys: one of a NATS user, one of an account and one of the kind curve.
   Put the seed of each, as text, into a secret of its own in AWS Secrets Manager.
3. Deploy the hub with the three public keys in `authCallout` and in the entry of `users` that `authCallout.serviceUser` names.
   Leave the hub's `topology` out for now.
   With `topology.natsAudience` the hub's own job signs in through this login, and the hub gives out `internalUrls` only after that job, so the two would wait for each other.
4. Make the database, a PostgreSQL server on Amazon RDS with IAM sign-in on.
   The login's user there is a member of `rds_iam` and may create tables in the login's database.
   Each task opens up to 17 connections, and twice as many tasks run during an update.
   So `max_connections` has to be at least 34 for each of `replicas` and 20 more, which RDS gives an instance with 2 GiB of memory for three tasks by default.
5. At the sign-in service, allow the login's task role to ask about tokens.
   Its ARN is that of `<namePrefix><component name>-task-role` under `iamPath`, so it is known before the role exists.
   The component's output `taskRoleArn` holds it.
6. Let the security group reach the hub, the database, the sign-in service, and the APIs of AWS.
7. Deploy the component without `databaseId`.
   The container `login-migrate` makes the tables, and its one line in the log group is the id of the database.
8. Give that id as `databaseId` and deploy once more.
   From then on a task whose `databaseUrl` names another database does not become ready.
9. Give the hub its `topology`, and deploy what else signs in at the hub by token.

| Input | Default | What it sets |
| --- | --- | --- |
| `natsUrls`, `nativeNatsUrls` | The first is required | All of the hub's `internalUrls`, and the servers of the mailboxes where those are others |
| `authCallout`, `loginUser` | Required | The hub's own `authCallout`, and the entry of its `users` that `authCallout.serviceUser` names |
| `signInService` | Required | The address of the sign-in service, and the audience of the token with which the program asks it. The audience is not `natsAudience` |
| `awsOidcIssuer` | Required | The issuer of the tokens of the account's roles, also where no service signs in as a role |
| `databaseUrl` | Required | `postgres://<user>@<endpoint>.rds.amazonaws.com:5432/<database>?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem`. An address with a password is refused, because everybody who may read the task definition would see it |
| `databaseResourceId` | Required | The resource id of the database's cluster or instance, `cluster-<ID>` or `db-<ID>`. The role may sign in to that one as the one user of `databaseUrl` |
| `seedSecretArn`, `issuerSeedSecretArn`, `xkeySeedSecretArn` | Required | The full ARNs of the secrets with the seeds of the user, of the account and of the curve key |
| `secretKmsKeyArns` | None | The ARNs of your own KMS keys that encrypt these secrets |
| `settings` | Required | Every other setting of the program by its name, `BROKER_NATS_LEGION_PROJECTS` and `BROKER_NATS_LISTENER_MACHINE_IDS` among them. The second also holds each machine id that `BROKER_NATS_SERVICES` names, as that of Dispatch. Where services of Kubernetes sign in at this hub too, also `BROKER_NATS_K8S_AUDIENCE`, `BROKER_K8S_OIDC_ISSUER` and `BROKER_K8S_OIDC_AUDIENCE` |
| `programRecords` | None | The JSON text of the stack's program records, the same that `aws:ReadService` has. Required where `BROKER_NATS_SERVICES` has a `dispatch` entry |
| `routesTargetGroupArn` | None | A target group for the program's routes, [below](#the-routes-of-the-login) |
| `replicas` | 3 | From 1 to 10 tasks |
| `cpu`, `memory` | `2048`, `4096` | In the units of an ECS task |

An update starts all new tasks beside the old ones, and ECS stops an old task only once a new one has been ready for 30 seconds.
A change of `programRecords` is such an update, so a right that the new text leaves out ends once the old tasks are gone and the connections that they let in have signed in again.
The task definition holds that text, and ECS takes no task definition above 64 KiB.

### A task of the login does not become ready

ECS replaces a task that has not been ready for about six minutes, and ends the deployment after three of them.
The first deployment has no earlier one to go back to.
The logs of `login-seeds`, `login-migrate`, `login-nats-token`, `login-sign-in-token` and `login` in the log group say what is missing.
If an input was wrong, `pulumi up` with the right one starts a new deployment.
If the cause was elsewhere, start one with `aws ecs update-service --cluster <cluster> --service <service> --force-new-deployment`.

Two alarms tell when nobody can sign in by token: one when no task runs, and one when no task has answered the hub for five minutes.
For the second, the container `login-level` of each task writes the lowest `broker_nats_callout_login_level` of the hub's sets of servers into CloudWatch as `LoginLevel` of the namespace `EnvoyLogin`.

### The routes of the login

An operator's command calls the program's routes on port 13390, the component's output `routesPort`, and takes only an `https` or a loopback address.
The program speaks no TLS, and by default nothing outside a task reaches the port.
To open it, name a target group of type `ip` of a load balancer with a certificate in `routesTargetGroupArn`.
Its health check asks `/readyz` on port 13392, and the security group lets the load balancer in at both ports.

### The cut on AWS

With `BROKER_NATS_SERVER_NAMES` in `settings`, the login cuts a connection at the hub within 10 seconds after its right has ended.
The component then adds the entry `connection-cut/-/*=<the login's task role>` to `BROKER_NATS_SERVICES`, and refuses such an entry from you: ECS alone can take this role on, and no other task has it.
Without the setting nothing is cut, as the preview warns, and the end of an account, `POST /v1/nats/ends`, gets the answer `cut_off` and is not stored.

The cut needs three things:

- `BROKER_NATS_SERVER_NAMES` holds the name of every server of the hub, parted by commas.
  The output `serverNames` of `aws:NatsService` has these names.
  With `nativeNatsUrls`, `BROKER_NATIVE_NATS_SERVER_NAMES` holds the names of those servers in the same way.
  Where it is missing, nothing is cut at those servers, and the preview warns of that too.
  While one name is wrong or missing, no end counts as done.

- `natsUrls` holds all of the hub's `internalUrls`.
  With `internalUrl` alone, the address of the first server, an end stays open while that server is away.

- The sign-in service says in `records` whose a session's token is.
  For a token that it gave for an AWS role's, that is the ARN of the role in `account` and the `iat` of the role's token in `account_token_issued_at`.
  The login also takes an answer without them, and then no end reaches that session.

`envoy-admin hub end --without-cipher --login-url <address of the routes> --account <ARN of the role> --reason <why> --token-file <your token>` ends all tokens that the role got up to now.
So the good tasks of that role stay out too until they have a new token.
One task alone cannot be ended, because its token does not name it.

A third alarm, `<the service>-cut-overdue`, tells when the login could not find that the connections of an ended right are gone.
The container `login-level` writes each rise of `broker_nats_cut_overdue_total` as `CutsOverdue` into the namespace `EnvoyLogin`.
The broker's guide says what each reason means: "What to alert on" in `docs/site/src/content/docs/broker/operate.md`.

## Deploy the read service on AWS

`aws:ReadService` runs [`envoy-catchup`](../cmd/catchup/README.md) as a Fargate service in the cluster, the subnets and the security group that the consumer names.
It signs in to the hub as a task role of its own, which ECS alone can take on and no other task uses.

Do these steps in this order, and deploy fan-out after them:

1. Add two entries to `BROKER_NATS_SERVICES` of the auth service, `catchup-store/-/*=<role>` and `catchup-answer/-/*=<role>`.
   The `<role>` is the ARN of `<namePrefix><component name>-task-role` under `iamPath`, so it is known before the role exists.
   The component's output `taskRoleArn` holds it.
2. Update the auth service to the release of this plugin or a later one.
3. Make the stores of [fan-out's step 3](#deploy-fan-out-on-aws).
   Then keep [the order of the first start](../cmd/catchup/README.md#the-first-start-on-a-stack) for the hub's login level and for the look whether `KV_envoy_session_records` is empty.
4. Deploy the component.

The container `read-service` of a task starts once the container `read-service-nats-token` has written the first token.
Where it does not start, the log of `read-service-nats-token` says why.

| Input | Default | What it sets |
| --- | --- | --- |
| `programRecords` | Required | The JSON text of the stack's program records, the same that the auth service has. They say which topics a program may follow. A release of `envoy-catchup` that does not know `ENVOY_CATCHUP_PROGRAM_RECORDS_FILE` ignores them. A change of this input replaces the tasks, one after the other |
| `githubRepositoryRenames` | None | The former names of GitHub's repositories, the same as on `aws:WebhookListener` |
| `sourceCheck` | `false` | Whether a page of stored messages leaves out those whose stated source may not stand on their subject |
| `replicas` | 2 | How many replicas run |
| `oldMailGib` | None | From 2 to 6: how many GiB of [old mail](../cmd/catchup/README.md#old-mail) the replica that reads it may hold. Keep [its rollout order](../cmd/catchup/README.md#order-of-the-rollout), and set it before real agents use the hub |

A replica has one CPU and 2 GiB of memory, and with `oldMailGib` 2 GiB more than that input.
Without `oldMailGib`, a session that lacks more than 256 messages gets none of them.
An update counts a new replica once it has been ready for 45 seconds, and stops an old one only then.
Nothing collects the metrics of a replica on AWS: the component has only an alarm for a service with no running task.

## Deploy fan-out on AWS

`aws:Fanout` runs `envoy-fanout` as a Fargate service in the cluster, the subnets and the security group that the consumer names.
It signs in to the hub as a task role of its own, which ECS alone can take on and no other task uses.

Do these steps in this order:

1. Add two entries to `BROKER_NATS_SERVICES` of the auth service, `fanout/-/*=<role>` and `fanout-answer/-/*=<role>`.
   The `<role>` is the ARN of `<namePrefix><component name>-task-role` under `iamPath`, so it is known before the role exists.
   The component's output `taskRoleArn` holds it.
2. Update the auth service to the release of this plugin or a later one, and then [the read service](#deploy-the-read-service-on-aws).
3. Make the stores with the hub's `topology` input, which needs a hub of three servers.
   In `topology.stores`, list `ENVOY_MAILBOXES`, `KV_envoy_fanout`, `KV_envoy_fanout_liveness`, `KV_envoy_private_projects` and `KV_envoy_session_records`.
   They count for 109 GiB of the hub's `maxFileStoreGb`, whose default is 9, so raise that input first and leave room for the log.
   The listener makes the log, `ENVOY_NOTIFICATIONS`.
4. Run the topology job once more when the log stands, [as for a new hub](#start-the-message-server-listener-and-dispatch-in-one-update).
   It then makes fan-out's readers of the log and [turns on `deny_delete` and `deny_purge`](docs/nats-hub.md#the-auth-service), for which fan-out waits.
5. Deploy the component.

The container `fanout` of a task starts once the container `fanout-nats-token` has written the first token.
Where it does not start, the log of `fanout-nats-token` says why.

The inputs `image`, `natsUrls`, `natsAudience`, `instructionsFrom`, `quietCopies` and `replicas` are those of `gcp:Fanout`.
One hub holds the log and the mailboxes, so there is no `nativeNatsUrls`.
`cpu` and `memory` are in the units of an ECS task, `2048` and `8192` by default.
An update counts a new replica once it has been ready for 30 seconds, and stops an old one only then.
Nothing collects the metrics of a replica on AWS: the component has only an alarm for a service with no running task.

## A lost message stops fan-out

Fan-out compares the messages that it knows with those that the NATS servers still give.
Where a server lacks one, fan-out writes a note at `sign.<slice>` in the bucket `envoy_fanout`, and every slice stops.
No session of the native path gets mail then, and nothing is lost by the wait while the log still holds the messages, which is for 72 hours.
The log line `fanout: a store shows a sign of loss, so every slice stops until an operator has looked` has the slice and the number.

`envoy-infra fanout sign` ends a note, and so does a recovery of the store that the note names, since its new identity leaves the note without a meaning.
Do not delete one by hand: fan-out would go on over a loss.
Restart no NATS server while a note stands.
A server that starts again takes the messages of the one that leads, and can lose good ones that way.

**A deployment without an operator,** such as one for tests whose messages may be lost, can't run this command.
There, set up the servers of the mailboxes anew and empty, all of them together, and make their stores again with `envoy-infra topology apply --set native`.
The log can stay.
Where one set of servers holds everything, set up that one anew, with `--set one`.
Fan-out then starts as after the loss of all three servers.
Do not empty `envoy_fanout` alone: fan-out compares the copies in the mailboxes with the log again, and can stop once more.

### Run the command

```sh
export NATS_URLS=<the servers of the log>
export NATIVE_NATS_URLS=<the servers of the mailboxes, where those are others>
envoy-infra fanout sign \
  --token-file <an operator's token> \
  --kubeconfig <file> \
  --namespace <the namespace of the servers of NATS_URLS> \
  --statefulset <their StatefulSet> \
  --native-namespace <the namespace of the servers of NATIVE_NATS_URLS> \
  --native-statefulset <their StatefulSet> \
  --native-stepdown-token-file <a token of the login stepdown there>
```

Give the addresses that fan-out itself has.
Leave `NATIVE_NATS_URLS` and the three flags that begin with `--native-` out where one set of servers holds everything.
Servers with the account layout `native` let no operator move a lead, so there the command moves it with the login `stepdown`.
These flags are for a hub in Kubernetes, with three servers in each set.
For any other hub, see [a hub outside Kubernetes](#a-hub-outside-kubernetes).
In Kubernetes the command reads and writes the ConfigMap `envoy-lacking-servers`.
Each set has a namespace of its own, with such a ConfigMap of its own.
An entry in one of them holds back no server and no note of the other set.
The auth service has to be of this release or a later one, because it gives the operator the rights.
An auth service of this release does not serve the account layout `native` yet, so on such servers the command waits for a later one.
While a writer hold stands, or the auth service cannot read whether one does, the operator may not end a note.
Do not run the command while a writer hold stands.

Run it between 08:00Z and 01:30Z.
Outside these hours the cloud can restart a machine of the cluster, and no lead may move then.
Where a freeze keeps the machines from restarting, give its end with `--freeze-ends <time>`.

The command gives each server the lead of the note's stream in turn, and compares what it shows with the note.
All turns together take 30 minutes at most.
It prints numbers, digests, stored times and names of servers, and never the text of a message.

### A hub outside Kubernetes

The one-machine, Docker Compose and Amazon ECS setups have no Kubernetes.
Name their NATS servers with `--servers` there:

```sh
export NATS_URLS=<the servers of the log>
envoy-infra fanout sign \
  --token-file <an operator's token> \
  --servers <name>[,<name>,<name>]
```

Give one name for a server that stands alone, or all three names of a cluster.
The name of a server is its `server_name`, which its monitoring port shows at `/varz`.
For a hub without the auth service, give the seed file of a static user with an operator's rights with `--seed-file <file>` in place of `--token-file`.
Where that user may take replies only below `_INBOX_envoy._operator`, give `--inbox-prefix _INBOX_envoy._operator` too.
The server of `single-node.compose.yml` has the name `envoy-nats`.
It checks no login, so any text in the file of `--token-file` is enough there.
`--servers` goes with no flag for Kubernetes or for a second set of servers, and not with `--freeze-ends`.

Four things are different from a hub in Kubernetes:

- The command runs at any hour, because no plan restarts these machines at night.
- On a server that stands alone no lead moves.
  The note goes when this server shows the right messages, or shows that they ended by age.
  Where it shows a wrong message, [no server holds the messages](#no-server-holds-the-messages).
- The command writes no entry, so the parts below on entries do not apply.
  Where a line says `repair its store` of a server, give that server an empty store, wait until it has the same messages as the others, and run the command again.
  Without such a line every server keeps its store, also one that showed a wrong message, since one of them can hold the last copy.
- Each run asks every server again, also one that showed a wrong message before.
  At the end of a run a server that showed everything right leads.
  Where none did, or the run ended early, restart no server, and run the command again.

### What an answer means

| The line says of a server | Meaning |
| --- | --- |
| `shows the right message` | The server holds what the note names |
| `shows ended by age` | The message was older than 71 hours, and the server has passed its number in good order |
| `shows not the right message` | The server has another message at the number, or none |
| `nothing is known of` | The server did not take the lead or did not answer, or `envoy-lacking-servers` names it |

The last lines say what became of each note, and the exit code is 0 only when no note counts any more.
The command reads the notes at one server, which can be behind the others: if the alert goes on after an exit code of 0, run it once more.

| The command says of a note | What to do |
| --- | --- |
| `removed` | Nothing. The slices go on within seconds |
| `counts for nothing` | Nothing. The note is about a store that was replaced since, and stops no slice |
| `stays: the noted messages are not at <server>` | That server lacks messages. [Repair it](#repair-a-server-that-lacks-messages) only where the command names it, by its entry or by a line that says `repair its store`. Otherwise every server keeps its disk, since this one can hold the last copy of another message |
| `stays: nothing is known of <server>` | Bring the server back, and run the command again |
| `stays: envoy-lacking-servers has the entry <key>` | Settle that entry first. It is in the namespace of the servers that hold the note's store. The note stays as long as an entry there names a server, or the store itself |
| `stays: its messages ended by age at some servers alone` | Run the command again after some minutes |
| `stays: no server has the noted messages` | [No server holds the messages](#no-server-holds-the-messages) |
| `stays: another line says what kept the run from its end` | Put right what that line names, and run the command again |
| `stays: run the command again: it was written anew` | Fan-out has found an older loss. Run the command again |
| `stays: nothing shows whether its store is a present one` | The mailboxes hold no copy that tells. Leave the note, and ask the owner of fan-out |
| `every note stays` | The command could not check any note, and the line says why, for example a wrong name in `--servers`. Put that right, and run the command again |
| `every note of these servers stays` | The same, for the notes of one set of servers |

### Repair a server that lacks messages

Each entry of `envoy-lacking-servers` is a reason why no server of its set may restart.
Where a server shows a wrong message and another shows the right one, the command writes the entry `person.fanout-sign.<server>`.
The entry has the streams, the numbers of the messages and the servers that showed the right ones.
From then on the command gives this server no lead, and keeps the note.

No program takes this entry out: a comparison of the servers counts messages, and can find a server with a wrong message equal to the others.
So the way out is yours:

1. Give the server a new disk, and wait until it has the same messages as the others.
2. Take the entry out, in the namespace of this server:

   ```sh
   kubectl -n <namespace> patch configmap envoy-lacking-servers --type json -p \
     '[{"op":"remove","path":"/data/person.fanout-sign.<server>"}]'
   ```

3. Run the command again. It removes the note when all three servers show the right message.

The command names no server where none is known to be better than the others.
That is so where no server shows the right message, and where each one that answers lacks a message that another has.
It also names none that can hold the last copy of another note's message.
That is so where it alone showed that message, where it gave no answer for one that no other server showed, and where the command could not read a note or not tell which store it is about.
Repair no server then, not even one that has an entry from an earlier run: every one keeps its disk until the command can read every note and names it.
The command's own entry stays then.

### The command's own entry

Before the first turn on a set of servers the command writes the entry `compare.fanout-sign` in the namespace of that set.
It takes the entry out once a server that lacks nothing leads again.
The entry stays after an interruption, and where the command found a server with a wrong message and names none.
Run the command again: the next run goes on with it.
Where no note of the set counts any more, the next run takes the entry out once it is older than 30 minutes.
A younger entry can be that of a run that still goes on, so the command leaves it and exits 1.

### No server holds the messages

The messages are gone from every server.
The command does not remove the note, because fan-out may not go on in the same stores: their numbers will come again with other messages.
The way on is a recovery without a restore, which gives the log and the mailboxes new identities.
Then the note counts for nothing, and fan-out goes on behind the loss.
No command of this release does that recovery.
Leave fan-out stopped, keep the disk of every server, and ask the owner of the NATS hub.

## Census readers

`envoy-infra census readers` names each reader that delivers to a subject that a store of the same account takes.
A reader is a JetStream consumer, and a store is a stream.
The command asks each NATS server's monitoring port, changes nothing and needs no credential:

```sh
envoy-infra census readers \
  --server n-0=http://<address of n-0>:8222 \
  --server n-1=http://<address of n-1>:8222 \
  --server n-2=http://<address of n-2>:8222
```

Name every server of the hub, each by the address of its own port and never by an address that they share.
From outside the cluster, forward port 8222 of each pod to a port of its own.
Use the release that you are going to deploy, because the command compares the readers with the stores that this release declares too.

### What a finding means

The store stores each message that the reader delivers as a new message.
A NATS server with the rule against this refuses to make such a reader, and refuses to give a store a subject to which a reader delivers.
A reader from before that rule goes on, but nobody can make it again after it ends.
So find these readers before you roll out a server build with the rule.

| The line begins with | Meaning |
| --- | --- |
| `found, now:` | A store takes the subject now. |
| `found, only after the deploy:` | No store takes the subject now, but a store of this release does: a store of `envoy-infra topology list --json --set one --webhook-intake`, or the notification stream on a hub that has one. |

Each line gives the account, the store, the subject, the reader, the stream that it reads and a server that knows it.
A reader's name and its subject can hold the name of a project or a session, so keep the output out of public places.

### What to do with a finding

1. Find the program that made the reader, from the reader's name and subject.
2. Change the program so that it delivers to a subject that no store takes, such as an inbox, or stop it if nobody needs it.
3. Delete a reader that stays: `nats consumer rm <stream> <reader>`.
   A cluster does not find a direct reader by its name.
   A direct reader is only in the memory of the server that the line names, so restart that server to end it.
4. Run the command again until its last line says `total: 0 found`.

### When the command gives no result

It exits 0 when every server answered, also when it found readers.
It exits 1 when the reading is not complete, names the reason and says nothing of the readers.
Then correct the cause and run it again:

- A server did not answer within 30 seconds, or answered with an error or with more than 64 MiB.
- A server was not ready: it still starts, it ends, JetStream has no leader, or the server is behind its leader.
- The cluster has more JetStream servers than `--server` names.
  JetStream counts a server that has gone for good until `nats server cluster peer-remove <server>` takes it out.
- Two names lead to one server.
- JetStream is off on a server, or its answer has no accounts, streams, consumers or configuration.

It exits 2 for a flag that it cannot use.

### What the command cannot show

- An answer does not show that direct readers were left out, because nats-server does not count them.
  The command always asks for them.
  A program that gives its own answers to `natscensus.FindStoredReaders` must ask for them too: `direct-consumers=true` at `/jsz`, or `direct_consumer` in the request to the system account.
- The reading is of one moment.
- On a hub with an account layout, a store that moves to another account is compared only where it is now.
  A store that no account has yet is compared in every account.

## Writer hold recovery

### Restoring a lost hold row

The route stores a restored row only at one above the highest gen
its log holds, which no command can read: a restore at any other gen is refused naming that gen
(`restore_gen`), which `Bootstrap` answers as a `RestoreGenError` once the log holds entries. Each
log entry carries the row the operator signed, with its signing time and signature, and the route
judges a restore only by a latest entry that verifies and that its floor of the row takes, so it
refuses a restore at or below a row it served, read or wrote, and a log emptied under one: each is
409 `below_floor`, and nothing is stored. The client bounds the gen too: once it has verified a row
at gen N (read, moved or restored it), every restore it sends, `released` and `Bootstrap`'s gen 1
included, goes at N+1 alone, and any other gen is `ErrUnknown` with nothing sent. A client that has
seen no row, a process that has just started, has no seen gen, and then only the route bounds it.
A row lost mid-hold is restored `held` with its hold id (`RestoreRow`, which sends it at N+1, or
follows `restore_gen` once when it has seen no row); `RestoreRow` reads the hold's journal first and
refuses `held` for a hold whose `hold release` or `hold abort` is done, and the route stores `held`
only after a verified `prepare` or `held` entry of the same hold id, so a hold that `hold abort`
from `prepare` ended, which leaves no journal entry, is not held again. A row lost after a hold
ended, or before the first, is restored `released`: take the gen the `RestoreGenError` names and run
`RestoreRow` with it, `released` and no hold id (or the ended hold's), which reads no journal and
sends the row once at that gen. A row lost while the hold is `prepare`, before its journal starts
or after, is restored the same way, `released` with that hold's id, the row `hold abort` from
`prepare` would have written. When the journal was written, `hold abort` then runs on the released
row: Admit admits it while the journal shows prepare (no done `hold set`, no ended entry), the
cohort-delete route deletes the hold's cohort on that row, and abort's done entry ends the journal.
When the row was lost before the journal was written, there is nothing for Admit to read: run
`hold abort`, whose cohort delete the route admits on the released row of a hold with no done
record, and which writes no entry. The next hold starts with `hold set` and a new hold id. The route
stores `released` only after a verified `released` entry; after a `prepare` entry only with that
entry's hold id, since a `prepare` row refuses no client and a `released` row under another id, or
none, would leave the prepared hold's cohort and journal where no command reaches them (409
`hold_mismatch`, whose `hold_id` field names the prepared hold, `RouteError.HoldID` in the
operator's client: name it and restore again); or after a `held` one whose hold's signed journal
shows `hold release` or `hold abort` done. After any other `held` entry it refuses
`bad_transition`, so no restore frees every client while a command of a hold may run. Whatever the
latest entry, it first reads every hold's journal, an ended hold's included, against the broker's
record floor, its signature and the log: an older version than one the broker wrote or served,
one that does not verify, or one bound to rows this log does not hold is unknown (409
`below_floor`). A journal is bound to the log by its entries: each names the hold row it was
written under, its gen and signing time (`Operation.Row`: the row `Admit` read for an intent, the
row read when a done or stop entry is written), and a journal one of whose entries names a row
the verified log does not hold, or names none, is refused: another history's journal put back
without the log entries it names, or one whose hold's log entries were cut or deleted. An entry
whose row's log entry is there but does not verify is refused naming that entry's signature error,
and the key id when its key has left `BROKER_NATS_HOLD_SIGNING_KEYS`. A journal whose entries all
name rows the log holds binds, another history's included when the writer puts back its log
entries too (the cases that still store, below). It then refuses a `released` row, naming a hold
or none, while a hold's signed journal shows `hold set` done and no end, or shows `hold set` not
done while the verified log holds that hold's `held` entry: that hold is held by its own record. A
done `hold release` or `hold abort` shows a hold ended. A verified `released` entry naming a hold,
at any gen, shows it ended only while its journal shows the end that history admitted: `hold
release`'s or `hold abort`'s intent as that command's latest entry, cut before its done entry, and
no other command's intent pending. Nothing else shows a hold ended. After a point-in-time restore,
or saved rows put back into a log cut back, the log holds entries of two histories: gens and
signing times say nothing across holds, so a later hold's `prepare` says nothing of a hold, and the
live hold's own `released` entry from the other history says nothing of whether this history ended
it, so it ends a hold idle between commands, stopped, or running one no more than it ends one whose
journal admitted no end. Each refusal names the hold, and for a signature whose key has left
`BROKER_NATS_HOLD_SIGNING_KEYS` that key's id (`RouteError.Message` in the operator's client); it
advises restoring the row `held` with the hold's id only when the route admits that restore, after
a log whose latest entry is that hold's own `prepare` or `held` entry, and otherwise names the
log's latest entry by its phase, gen and hold id. The log and the floors are per database and per
process: a database writer who empties the log, or cuts it back to an earlier entry, lets
`Bootstrap` or a restore at the gen it names write a row again on a replica that has served no row
since it started, sent by a client that has seen no row; the journals stop a `released` row then
only while a hold's journal shows it held.

Three cases still store a `released` row while a hold is live, each a database writer's. First,
the live hold's own `released` entry from another history put back with `hold release`'s or `hold
abort`'s intent written and the row not yet moved: the end was begun, but in `hub-restore` its
check may not have run, `hold release`'s disk check or the check in which `hold abort` compares
each disk with the done prove's record, and may write a stop, before it moves the row. Refusing it
would refuse a genuine end cut after its intent. Second, the live hold's `held` entry deleted while
`hold set` runs, which makes the log look like an abort from `prepare`. Third, another history's
journal of the live hold put back together with the log entries it names, from a fork taken while
the row was `held`: every entry that history wrote while the row sat at `held` names the `held`
row both histories share, and each entry it wrote under a row it moved to, its release's done
entry, names that history's own `released` row, which the writer puts back too, so the journal
binds, with no restart; nothing in the database tells that state from that history's own lost
row. A history cut after its row's move and before its release's done entry wrote no entry under
a row it moved to: every entry of its journal names the shared `held` row, so the journal binds
even put back alone, and the restore is then refused 400 `bad_transition`, since the journal
shows `hold set` done and no end. Put back with that history's `released` entry, it stores, not
because of the binding but because that entry ends the hold by the rule for a `released` entry
above: its journal shows `hold release`'s intent as that command's latest entry, cut before its
done entry. Any copy of the hold tables taken while a hold was live is the third case's input, so
a saved copy of them from mid-hold is as sensitive as a writer's access. A floor both
replicas share, kept outside the database, is the remedy for this case.

The residual: a database writer can leave the operator no restore on any route, and that lasts
after the writer stops. Each of these does it: one unsigned insert of a done record under a hold
id no hold uses; an older version of any hold's journal put back, an ended hold's included,
whether on a replica that saw the newer one or, for a version from while the hold was held, on
any replica; another history's journal of a hold put in this one's place without the log entries
it names; a live hold's done record deleted; an ended hold's `released` entry deleted; the log cut
back under any hold's entries while that hold's journal stays; or an entry from another history
put back above a live hold. Every `released` restore is then refused, and a `held` one too unless
the log's latest entry is that hold's own and its done record is there; with
`BROKER_NATS_HOLD_READ=true` every client but the operator and the `connection-cut` login is refused meanwhile. No route can tell
such a record from a live hold's journal a writer broke, and skipping it would free every client
mid-hold. The refusal names the rows: 409 `below_floor` naming the hold whose done record does not
verify, is older than one the broker saw, or holds an entry whose hold row the log does not hold
(naming the entry and that row's gen) or whose log entry does not verify (naming the entry, the
signature error, and the key id when its key has left the list, with step 4 of the rotation below
as the repair); 400 `bad_transition` naming the hold whose journal shows it held while the log's
latest entry, named by its phase, gen and hold id, is not that hold's, and when the log names that
hold released, the released entry's gen with the two causes the route cannot tell apart: that
entry put back from another history, or an older version of this hold's journal put back; or 400
`bad_transition` naming the hold of a latest `held` entry that has no done record. The hand repair,
by an admin of the database that holds the hold's rows, starts by reading the named hold's rows (`select * from nats_hold_records
where hold_id = '<hold>'` and `select * from nats_hold_log where hold_id = '<hold>' order by gen`),
then by cause:

- A done record no hold of the operator's wrote: delete it by name (`delete from nats_hold_records
  where hold_id = '<hold>' and kind = 'done'`), then send the restore again.
- A journal put back, another history's or an older version, or a done record or log entries
  deleted: restore them from a backup, then send the restore again. A journal whose entry names a
  row the log lost to a cut-back, of a hold whose journal shows it ended, may instead be deleted by
  name; then restart each broker replica that served the row before the cut, since a replica that
  did not start again keeps refusing the cut log under the row it served (409 `below_floor`), and
  send the restore again.
- An entry from another history put back above a live hold, which the refusal names as the log's
  latest entry or as the `released` entry naming the hold: first compare the named hold's journal
  with a backup. When the backup holds a later version of it, one that shows `hold release` or
  `hold abort` admitted or done, the journal was put back older and that `released` entry is the
  hold's genuine end: restore the journal (the case above) and keep the entry, since deleting it
  would hold an ended hold again. Otherwise delete the entry by gen
  (`delete from nats_hold_log where gen = <gen>;`); restart each broker replica that answered a
  restore since it was put back, since judging that restore took the entry into the replica's
  floor of the row, which then refuses the log below it until the replica starts again; then
  restore the row `held` with the live hold's id.

### Rotating the hold signing key

`BROKER_NATS_HOLD_SIGNING_KEYS` is the one list every hold row,
record, log entry, record delete and cutover row verifies against, and so is every records-only
copy (`internal/bus/kvrecords`), which is signed with the same key. Every signature names its key:
it is `<key id>.<signature>`, the key id the unpadded base64url of the first 8 bytes of the public
key's SHA-256 (`signedrecord.KeyID`), which holds no key material. A record whose key has left the
list reads as unknown, and a done record that does then refuses every `released` restore, naming
the hold and the key id; so does a journal the new key wrote last whose entries name log entries
the old key signed, naming the entry and the old key id. The log and the journals are kept: no
route deletes a log entry or a done record, so after any hold the old key signed, its rows stay
until step 4, the hand repair, deletes them, and until then the old key stays in the list,
verify-only. Verify-only is the operator's practice, not a rule the broker enforces: the broker
takes any write a listed key signs. So a rotation goes in this order:

1. Add the new public key to `BROKER_NATS_HOLD_SIGNING_KEYS` beside the old one, and roll it out to
   the broker and to every command that verifies the hold's rows.
2. Sign with the new key alone, and destroy the old private key: the operator's commands hold only
   the newest private key. Then, in a routine rotation, run one hold under the new key, which
   re-signs the hold row, and within it re-sign the cutover row of the family `session` with
   `PutCutover` at the state it holds, so the first read in step 3 lists neither and step 4 deletes
   neither. The broker takes no other family, so a cutover row of another one stays signed by the
   old key: step 3 lists it, and step 4 deletes it.
3. Read which stored rows the old key signed, by its id (`<old>` below), in the login's database: the
   one that `BROKER_NATS_LOGIN_DATABASE_URL` names, or the broker's own where it is unset. In the
   other one the read lists nothing, or rows that nobody reads any more. A signature written before
   signatures named their key has no dot, so `split_part` gives the whole signature and the read
   lists it too:

   ```sql
   select 'nats_hold' as tbl, gen::text as row from nats_hold where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_hold_log', gen::text from nats_hold_log where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_hold_records', hold_id || ' ' || kind || ' ' || key from nats_hold_records where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_hold_record_deletes', hold_id || ' ' || kind || ' ' || key from nats_hold_record_deletes where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_cutover', family from nats_cutover where split_part(sig, '.', 1) in ('<old>', sig);
   ```

   Then read which records-only copies it signed, with `<copies>` the directory the copies are
   kept under: each copy is a directory whose `manifest.sig` opens with its key's id and a dot, or
   holds no dot when it was written before signatures named their key. The read first counts the
   copies, and when the directory holds none it says so on stderr, naming the directory. Its exit
   status is 0 when it lists a copy the old key signed, 1 when the directory holds copies and none
   is the old key's (the clean answer), and 2 when the directory holds no copy at all, so a wrong
   directory never reads as clean, to a person or to a script that reads stdout or the exit status.
   It runs in a subshell, so pasted into an interactive shell its exit does not close that shell:

   ```sh
   ( count=$(find <copies> -name manifest.sig | wc -l)
   if [ "$count" -eq 0 ]; then echo "no manifest.sig under <copies>: not the records-only copies' directory" >&2; exit 2; fi
   grep -rlE --include=manifest.sig '^(<old>\.|[^.]+$)' <copies> )
   ```

4. The hand repair, which removes the old key. With no hold live, a database admin deletes by name,
   in the same database, every row the first read lists, the hold row and the cutover rows included,
   and for each log entry it lists, first the journal of that entry's hold, since the journal names
   the entry (one the new key wrote last, of a hold that began under the old key, still names rows
   the old key signed, and the restore reads a journal naming rows its log does not hold as
   unknown):

   ```sql
   delete from nats_hold where gen = <gen>;
   delete from nats_hold_records where kind = 'done' and hold_id in (select hold_id from nats_hold_log where gen = <gen>);
   delete from nats_hold_log where gen = <gen>;
   delete from nats_hold_records where hold_id = '<hold>' and kind = '<kind>' and key = '<key>';
   delete from nats_hold_record_deletes where hold_id = '<hold>' and kind = '<kind>' and key = '<key>';
   delete from nats_cutover where family = '<family>';
   ```

   When the read listed the hold row, deleting it leaves the auth service's view unknown, so with
   `BROKER_NATS_HOLD_READ=true` every client but the operator and the `connection-cut` login is refused from that delete until the
   restore; the hold step 2 runs under the new key re-signs the row, and then the read lists no
   hold row to delete. The read lists the cutover row of `session` only when step 2's re-signing was
   skipped, or for a leaked key, whose cutover rows are deleted, not re-signed. Nothing writes a
   deleted row of another family again. Once its row is deleted, `session` has no cutover
   row until a hold's conversion or rollback writes one again (`Cutovers()`, which reads every
   family's row, fails on one left signed by a key no longer listed), and the streams census, which
   runs only once every family it declares has a `done` cutover row (INFRA-4015's plan), exits
   naming that step until the family is converted again, so a `hub-restore` hold, which a census
   completes, cannot complete either. Each copy the second read lists stops reading once the old
   key leaves the list: take it again with the new key, and delete the old one. Then remove the old
   key from the list, restart each broker replica (a replica that served the old row refuses an
   emptied or cut-back log under it until it starts again), and restore the row, when the read
   listed the hold row: `Bootstrap` when the log is empty, otherwise the restore at the gen its
   `RestoreGenError` names.

A key removed because it leaked takes step 4 as soon as no hold is live, since what it signed can
no longer be trusted, and its cutover rows are deleted rather than re-signed, since it may have
signed one no conversion wrote. When a hold is live, do steps 1 and 2 first, end the live hold
with the new key (`hold release`, or `hold abort` once a command stopped), and only then run both
reads in step 3 with the leaked key's id and follow step 4 as written.
