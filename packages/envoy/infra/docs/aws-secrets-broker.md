# AWS secrets broker

`envoy-infra:aws:SecretsBroker` runs `envoy-broker` on Elastic Container Service (ECS) Fargate.
It reads the deployment's credentials from AWS Secrets Manager and writes requests, grants and audit records to Aurora PostgreSQL.
Use an explicit `aws` provider and an explicit `command` provider, and pin `image` to an Envoy image digest containing both `envoy-broker` and `envoy-infra`.

## Network and database

- In load-balanced mode, set `certificateArn` to an AWS Certificate Manager (ACM) certificate and `hostname` to the internal name covered by it.
  Point private DNS at the Application Load Balancer.
  `privateDns.namespaceId` does this for a Cloud Map private namespace.
  `brokerUrl` is the exact HTTPS origin clients use in their proofs.

- For an existing Tailnet broker, keep `tailnet.image`, `clientSecretArn`, `tags`, `hostname` and `dnsName`.
  Its one node keeps its registration in Elastic File System (EFS).
  The service stops that task before starting its replacement so two tasks never write one node's persistent state.

- Supply `vpcId` and private `subnetIds` together to use a shared Virtual Private Cloud (VPC).
  Omit both to let the component make its own network.
  `clusterArn` selects an existing ECS cluster.
  Use `peers` to permit the broker's outgoing traffic to named security groups on private ports such as the NATS client port 4222.

- The component creates Aurora when `existingDatabase` is unset.
  To use an existing cluster, supply its native Relational Database Service (RDS) writer `endpoint`, `masterSecretArn`, `masterUsername`, `securityGroupId` and `clusterResourceId`.
  The bootstrap uses the master login, then the broker and dump task use Identity and Access Management (IAM) authentication as `agent_secrets_broker` and `agent_secrets_backup`.
  Set `databaseClientImage` to the digest of a PostgreSQL client image that supports the server's major version.

Keep the existing Pulumi component name, `namePrefix`, `iamPath` and provider registration during an upgrade.
The `adopt` option supplies aliases for a stack that previously registered the same children without a component parent.
Before the upgrade, populate the broker database and record the database, disk and backup bucket identifiers.
Run `pulumi preview --diff`, check for replacement or deletion of those resources, and repeat the credential read after applying. [Component install and database operations](../README.md)

## Callers and token exchange

`eksOidcIssuerUrl` accepts one cluster issuer URL or the broker's comma-separated `name=https://issuer` list.
The first entry is the default for a Kubernetes account without a suffix.
Keep the previous issuer first when moving a running broker to named issuers.
`podTokenAudience` defaults to `agent-secrets` and serves the broker's Kubernetes API, service login and enrollment calls.

`apiAccounts` accepts the existing map of caller name to account.
Add `apiAccountBindings` entries of `{caller, account}` when several accounts need the same caller.
List each account only once across both inputs.
The names are `dispatch`, `listener`, `token-reader`, `access-review` and `legion-daemond`.
A listener group can have accounts `system:serviceaccount:envoy:listener=old` and `google:listener@example-project.iam.gserviceaccount.com`.
A Google entry uses `googleOidcAudience` and optionally `googleOidcIssuer`. [What each caller may do](../../../../docs/site/src/content/docs/broker/operate.md#what-to-run)

Set `awsOidcIssuer` to your account's AWS-issued role identity issuer and `awsOidcAudience` to the dedicated broker audience.
An API caller's account is its full IAM role Amazon Resource Name (ARN), including its IAM path, such as `arn:aws:iam::123456789012:role/agents/workloads/listener`.
`awsMachineRoles` separately binds a full `{service, roleArn}` pair for a machine exchange.
For an EC2 machine, give the instance profile only the role it needs and have that role request an AWS web identity token for the broker audience.
A different role in the same account is refused.
Keep each deployment's AWS issuer and audience distinct from its Kubernetes and Google settings. [AWS outbound identity federation](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_outbound.html)

| Input | What the broker uses it for |
| --- | --- |
| `exchange.audience`, `exchange.issuers` | The audience of the projected Kubernetes token sent to the Dispatch exchange and the names of issuers that can sign it. Use a different audience from pod login, registration and NATS. Name the allowed issuers when several Kubernetes issuers are configured. |
| `exchange.accounts` | Entries with `account`, `person`, optional `project`, `session` and `issuers`. They issue a token for the named person. |
| `exchange.readAccounts` | Entries with `account`, `service`, `session` and optional `issuers`. They issue a read-only token. |
| `exchange.jobAccounts` | Entries with `account`, `projects`, optional `session` and `issuers`. They issue a token scoped to the job's projects. |
| `podRegistrars`, `podRegistrationAudience` | `{registrar, pod}` pairs and the audience of the pod token the registrar presents. Use exact Kubernetes service-account subjects. |
| `services`, `serviceLogins`, `serviceEnrollers` | The service-to-account map, the account-to-service login map and `{enroller, service}` pairs that give one service login permission to enroll pods for another service. |
| `machineLoginUrl`, `dispatchSignIn` | The browser page that completes device login. Set `dispatchSignIn` and supply the page URL to offer the Dispatch sign-in scope. |
| `signInClientId`, `signInClientSecretArn`, `signInDomain`, `signInIssuer` | The broker's browser sign-in client, externally stored client secret and allowed domain. The approval sign-in is off when the first three are unset. |

The caller passes its own projected token to the broker, and the role that calls Dispatch as the broker needs a different token.
Set `projectAccessUrl` to Dispatch's HTTPS URL and `projectAccessAudience` to the audience Dispatch verifies.
Dispatch must admit the broker's `taskRoleArn` for its project-access routes.
The task refreshes the file `BROKER_PROJECT_ACCESS_TOKEN_FILE` names, and the broker rereads it for its project-access checks.
For listener notices, set `envoyUrl` and a separate `envoyAudience` and allow the same role on the listener.
The task independently refreshes `BROKER_ENVOY_ACCOUNT_TOKEN_FILE`. [Broker API and runtime settings](../../../../docs/site/src/content/docs/broker/operate.md#what-it-depends-on)

## NATS authorization

Set `nats.urls`, the three Secrets Manager ARNs `nats.seedSecretArn`, `nats.issuerSeedSecretArn`, `nats.xkeySeedSecretArn`, and both nonempty lists `nats.legionProjects` and `nats.listenerMachineIds`.
The secret values are the raw NKey seeds of the callout user, the account issuer and the curve key.
Configure the hub with the matching public keys.
Each broker task reads the seeds into files and uses a read-only mount.
The input accepts the secret ARNs, and the broker process receives the file paths.

Give `nats.services` one entry per service grant.
For example, `listener/envoy-main/*=arn:aws:iam::123456789012:role/agents/workloads/listener` grants the specified listener role its listener permissions and requires `envoy-main` in `nats.listenerMachineIds`.
Set `nats.awsAudience` to a different audience from `awsOidcAudience`.
API and machine allowlists grant no NATS rights.
For other callers use `nats.k8sAudience` or `nats.googleAudience`.
Optional `nats.account`, `nats.clickHouseIssuer` and `nats.streamsOperatorMade` select the matching hub configuration. [NATS auth callout and grants](nats-hub.md#the-auth-service)

## Private Airlock proxy

Set `profilesSecretArn` to the full Secrets Manager ARN of the profiles JSON.
To serve the proxy, choose load-balanced mode and supply `airlock` with `hostname`, `privateZoneId`, an ACM `certificateArn`, `clientSecurityGroupIds`, `caCertificateSecretArn` and `caKeySecretArn`.
Use a private Route 53 zone and security groups attached only to authorized clients.
The component makes a separate internal Network Load Balancer for TLS on port 13381, so the CONNECT method reaches the broker's proxy socket.
The API continues to use its Application Load Balancer.
The Airlock files are read into a task-local volume and mounted read-only.
Place the file secrets in the broker's AWS region.
Add `fileKmsKeyArns` when these files or NATS seeds use customer-managed keys, and grant the broker's task role use of those keys in the key policies.

On `aws:Dispatch`, set `airlock.brokerUrl` from the broker's `brokerUrl`, `airlock.proxyUrl` from `airlockProxyUrl`, and `airlock.caCertificateSecretArn` from `airlockCaCertificateSecretArn`.
Set `airlock.audience` to the broker's AWS exchange audience and bind Dispatch's task role in the broker's `awsMachineRoles` as `dispatch-writer`.
Include Dispatch's task security group in `airlock.clientSecurityGroupIds` on the broker and permit Dispatch's egress to the proxy on TCP 13381.
Keep the Airlock private key separate in Secrets Manager.
Dispatch's trust file must cover both the proxy's TLS endpoint certificate and the certificates the Airlock presents for the upstream hosts.
Supply an ACM port-13381 certificate chaining to that trust bundle.
The certificate ARN output points to its Secrets Manager entry.
A new task loads the configured Secrets Manager versions on startup.
Rotate mounted files by rolling replacement tasks after changing the stored versions. [Airlock configuration and profile policies](../../../../docs/site/src/content/docs/broker/operate.md#network-and-trust)

## Rollout and alarms

Set `replicas: 2` in load-balanced mode to keep two ready tasks and add at most one during a rollout.
A larger service keeps its configured minimum ready count and may use up to 150 percent of that count during deployment.
The Application Load Balancer evaluates `/healthz` for readiness.
The ECS container check uses `/livez` on `127.0.0.1:13382`.
After the five-second drain, the broker can take up to 60 seconds to finish requests.
The task gives it 90 seconds.
Use a load generator at the HTTPS broker origin during a two-replica image roll and count every attempted, successful and failed call, including calls sent while each old target drains.

The collector scrapes `/metrics` every minute within the task.
The port has no service ingress.
The script sends aggregate CloudWatch metrics to the broker log group using Embedded Metric Format, without forwarding secret names, owners or tokens.
Use `alarmTopicArn` to send the broker's alarm and recovery transitions to the operator's Simple Notification Service (SNS) topic.
Without it the component makes a topic.
Connect its subscription before the trial.
The `metricNamespace` and `environment` identify the new time series.

| Alarm suffix | Condition and trial input |
| --- | --- |
| `unservable-secrets` and existing `policy-refused` | Make a trial secret with a valid value but an invalid required owner or tier tag. Check the old transition log alarm and the new gauge alarm while the secret remains unservable. Fix the tag and observe recovery. |
| `refusal-rate` | Send at least five refused calls per minute for three consecutive minutes to the API or Airlock. Use signed trial calls for a missing secret or account, and confirm an occasional single refusal does not alert. |
| `stale-policy` | In the trial, deny the full secret namespace refresh while PostgreSQL still answers. Keep reading until every replica's policy age reaches 600 seconds, then hold the condition for three periods. Restore the grant and observe a fresh policy on at least one replica. Missing samples also alert. |
| `broker-unavailable` | Scale the trial service to zero for 15 minutes and observe the alarm and its recovery after restoring the desired count. In Tailnet mode the existing `no-running-task` alarm should also fire when enabled. |
| Existing `broker-unhealthy-targets` and `broker-no-healthy-targets` | Take readiness away from a registered trial target and observe the first alarm. Take away every healthy target, or remove all registrations, and observe the second. Returning a ready task should clear both. |
| Existing `broker-5xx` | Make a request that reaches a registered broker and returns a 5xx during a controlled trial dependency failure. Check target 5xx metrics before the target is removed. |
| Existing `backup-dump-absent` | Verify one backup object can be restored to an isolated PostgreSQL database. To drive the alarm, suppress dump uploads for a full alarm window and then restore the schedule. The Aurora capacity alarm measures database use independently of the backup. |
| Existing Aurora `acu-saturated` | On the disposable Aurora cluster, run a sustained test workload until the AWS/RDS `ACUUtilization` metric is at or above 90 percent for three of four 15-minute periods. Stop the workload and confirm the capacity alarm clears. |

For the database outage trial, ECS may replace targets judged unhealthy by its load balancer even when the container liveness probe still answers.
Read ECS service events and the separate readiness and liveness results when diagnosing a replacement.
