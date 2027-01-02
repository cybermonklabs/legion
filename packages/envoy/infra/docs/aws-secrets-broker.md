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
  For a new cluster, set `auroraMonitoringRolePath` if the deployment can create monitoring roles only under a specific IAM path.
  Aurora uses the same 60-second enhanced monitoring interval with either path.
  Leave the setting unset when upgrading a cluster whose monitoring role uses the root path so that its ARN stays the same.
  To use an existing cluster, supply its native Relational Database Service (RDS) writer `endpoint`, `masterSecretArn`, `masterUsername`, `securityGroupId` and `clusterResourceId`.
  The bootstrap uses the master login, then the broker and dump task use Identity and Access Management (IAM) authentication as `agent_secrets_broker` and `agent_secrets_backup`.
  `databaseClientImage` selects the bootstrap image, which must provide `psql`.
  `backupClientImage` selects the scheduled dump image, which must be pinned by digest and provide `pg_dump` and `pg_restore` from the server's PostgreSQL major version or later.
  Each setting defaults independently to the component's pinned PostgreSQL 17 image. Set `backupClientImage` when the server runs PostgreSQL 18 or later.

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
| `services`, `serviceBindings`, `serviceLogins`, `serviceEnrollers` | Keep the service-to-account map in `services`. Add `{service, account}` bindings when a service has several Kubernetes accounts. Each account can appear once across the map and array. Use `serviceLogins` for login identities and `serviceEnrollers` for `{enroller, service}` pairs that can enroll pods for another service. |
| `machineLoginUrl`, `dispatchSignIn` | The browser page that completes device login. Set `dispatchSignIn` and supply the page URL to offer the Dispatch sign-in scope. |
| `signInClientId`, `signInClientSecretArn`, `signInDomain`, `signInIssuer` | The broker's browser sign-in client, externally stored client secret and allowed domain. The approval sign-in is off when the first three are unset. |
| `signInDeviceAudience`, `googleOidcAudience`, `googleVmServices` | Set the device OAuth client ID as `signInDeviceAudience` for `agent-secrets login`. Set `googleOidcAudience` for the machine's identity token and list the Google service accounts allowed to present it as `{service, account}` entries in `googleVmServices`. |
| `signInWorkspaceDomains`, `signInSessionSeconds` | List additional domains that belong to the primary Google Workspace. Set the approval sign-in lifetime in whole seconds from 1 to 86400. The default is 86400 seconds. |

The caller passes its own projected token to the broker, and the role that calls Dispatch as the broker needs a different token.
Set `projectAccessUrl` to Dispatch's HTTPS URL and `projectAccessAudience` to the audience Dispatch verifies.
Configure both inputs for a broker that serves Dispatch sign-in or checks holds for Dispatch users.
Dispatch must admit the broker's `taskRoleArn` for its project-access routes.
The task refreshes the file `BROKER_PROJECT_ACCESS_TOKEN_FILE` names, and the broker rereads it for its project-access checks.
For listener notices, set `envoyUrl` and a separate `envoyAudience` and allow the same role on the listener.
The task independently refreshes `BROKER_ENVOY_ACCOUNT_TOKEN_FILE`. [Broker API and runtime settings](../../../../docs/site/src/content/docs/broker/operate.md#what-it-depends-on)

The broker and Dispatch start serving while their token writers make the first request to AWS Security Token Service (STS).
While a token is missing or expired, calls that require that identity can fail until the writer refreshes the file.
The broker's project-access checks and listener notices and Dispatch's calls through Airlock use these files.
ECS application health checks and the usual API routes have no dependency on token freshness.
The writers retry STS failures and replace the files atomically, so a later call can succeed without a task restart.
The broker still waits for its required profiles, certificate and seed files, and Dispatch checks its certificate bundle before starting.
`RoleTokenFresh` reports `0` for a task with a missing or expired role token, and `1` when every configured file holds a current token.
It appears in the component's `metricNamespace` with its `Environment` dimension.
Read the `role-token-monitor` stream and the corresponding writer streams when the broker's `outbound-role-token-stale` or Dispatch's `airlock-token-stale` alarm opens.

## NATS authorization

Set `nats.urls`, the three Secrets Manager ARNs `nats.seedSecretArn`, `nats.issuerSeedSecretArn`, `nats.xkeySeedSecretArn`, and both nonempty lists `nats.legionProjects` and `nats.listenerMachineIds`.
The secret values are the raw NKey seeds of the callout user, the account issuer and the curve key.
Configure the hub with the matching public keys.
Each broker task reads the seeds into files and uses a read-only mount.
The input accepts the secret ARNs, and the broker process receives the file paths.
For every broker file input, provide the complete Secrets Manager ARN, including the partition, region, 12-digit account and six-character suffix AWS appends to the secret name.
The name can include paths and the characters `_`, `+`, `=`, `.`, `@` and `-`.

Give `nats.services` one entry per service grant.
For example, `listener/envoy-main/*=arn:aws:iam::123456789012:role/agents/workloads/listener` grants the specified listener role its listener permissions and requires `envoy-main` in `nats.listenerMachineIds`.
Set `nats.awsAudience` to a different audience from `awsOidcAudience`.
API and machine allowlists grant no NATS rights.
For other callers use `nats.k8sAudience` or `nats.googleAudience`.
Optional `nats.account`, `nats.clickHouseIssuer` and `nats.streamsOperatorMade` select the matching hub configuration. [NATS auth callout and grants](nats-hub.md#the-auth-service)
`nats.programRecords` is the JSON text of the stack's program records, whose `dispatch` record gives Dispatch its rights.
Set it wherever `nats.services` has a `dispatch` entry.
Each task writes the text to a file, and a changed text replaces the tasks.

## Private Airlock proxy

Use load-balanced mode and give the broker `profilesSecretArn` plus `airlock.hostname`, `privateZoneId`, `certificateArn`, `caCertificateSecretArn` and `caKeySecretArn`.
Keep the signing chain and its matching private key in separate Secrets Manager entries in the broker's region.
The profiles file must declare a proxy kind or a proof-of-possession (`dpop`) proxy block for the broker to open the socket.
The internal Network Load Balancer (NLB) terminates TLS and checks the broker task's actual TCP socket on 13381.
The broker API's Application Load Balancer (ALB) checks `/healthz` separately on 13380.

Dispatch verifies the NLB hostname against its AWS Certificate Manager (ACM) endpoint certificate before sending CONNECT.
Inside the tunnel it verifies the leaf that the broker signs for the upstream hostname.
If the two chains share a root, use that root for both components.
If they use different roots, set the broker's optional `airlock.releaseRootsSecretArn` to a certificate-only PEM secret containing the NLB endpoint's CA root.
The broker appends those roots to the signing root in each grant, so grant recipients can verify the proxy's outer TLS connection and the broker-signed leaf inside the tunnel.
The broker refuses a release roots file that contains a private key or a PEM certificate that cannot act as a CA.
The broker's signing certificate entry still holds its signing chain in order, ending at its root.
For Dispatch provide a separate certificate-only secret containing both roots as `airlock.caCertificateSecretArn`.
During a root rotation, include the current and next roots in each affected trust bundle before switching certificates.
Use a certificate trusted by Dispatch's system trust store for the broker API ALB.
After rotating a stored file, replace the tasks that load it at startup. [Airlock configuration and profile policies](../../../../docs/site/src/content/docs/broker/operate.md#network-and-trust)

### One stack in a shared VPC

Start with the sandbox's Dispatch and broker inputs, including the same VPC and private subnets in at least two Availability Zones, the workload role path and permissions boundary, and explicit AWS, Command and Random providers.
Associate the Route 53 zone for the proxy and the Cloud Map private namespace for the broker API with that VPC.
Use separate DNS suffixes for the two namespaces.
Give the tasks outbound HTTPS for their AWS endpoints, and give the broker outbound HTTPS to the trial upstream.
Enable [AWS outbound identity federation](../README.md#aws-role-identity) and use the issuer returned for that sandbox account.
The example below adds Airlock to those inputs in a Go Pulumi program that imports `github.com/sjawhar/envoy/infra/aws` as `envoyaws` and `github.com/pulumi/pulumi/sdk/v3/go/pulumi`.
Set the arguments `accountID` and `issuer` from the sandbox account and set `bundleKeyArn` to the exact customer-managed key ARN that encrypts the broker's public certificate secret.
The example assumes the certificate, profile and signing-key secret versions already exist and the key policy delegates use to IAM in the sandbox account.

```go
func addTrialAirlock(
	ctx *pulumi.Context, dispatchArgs envoyaws.DispatchArgs, brokerArgs envoyaws.SecretsBrokerArgs,
	accountID, issuer, bundleKeyArn, proxyHostname, proxyZoneID, proxyAcmArn, caSecretArn, caKeySecretArn string,
	opts ...pulumi.ResourceOption,
) error {
	const dispatchName, audience = "dispatch", "sandbox-airlock"
	dispatchArgs.NamePrefix = "trial-"
	if dispatchArgs.IamPath == "" {
		dispatchArgs.IamPath = "/" + dispatchName + "/"
	}
	dispatchRole := "arn:aws:iam::" + accountID + ":role" + dispatchArgs.IamPath +
		dispatchArgs.NamePrefix + dispatchName + "-task-role"
	brokerArgs.VpcId, brokerArgs.SubnetIds = dispatchArgs.VpcId, dispatchArgs.SubnetIds
	brokerArgs.AwsOidcIssuer, brokerArgs.AwsOidcAudience = pulumi.String(issuer), audience
	brokerArgs.AwsMachineRoles = append(brokerArgs.AwsMachineRoles, envoyaws.SecretsBrokerMachineRoleArgs{
		Service: "dispatch-writer",
		RoleArn: dispatchRole,
	})
	brokerArgs.FileKmsKeyArns = append(brokerArgs.FileKmsKeyArns, pulumi.String(bundleKeyArn))
	brokerArgs.Airlock = &envoyaws.SecretsBrokerAirlockArgs{
		Hostname:               proxyHostname,
		PrivateZoneId:          pulumi.String(proxyZoneID),
		CertificateArn:         pulumi.String(proxyAcmArn),
		CaCertificateSecretArn: pulumi.String(caSecretArn),
		CaKeySecretArn:         pulumi.String(caKeySecretArn),
	}
	broker, err := envoyaws.NewSecretsBroker(ctx, "secrets-broker", &brokerArgs, opts...)
	if err != nil {
		return err
	}
	dispatchArgs.Airlock = &envoyaws.DispatchAirlockArgs{
		BrokerUrl:              broker.BrokerUrl,
		ProxyUrl:               broker.AirlockProxyUrl,
		ProxySecurityGroupId:   broker.AirlockSecurityGroupId,
		CaCertificateSecretArn: broker.AirlockCaCertificateSecretArn,
		CaCertificateKmsKeyArn: pulumi.String(bundleKeyArn),
		Audience:               audience,
	}
	dispatch, err := envoyaws.NewDispatch(ctx, dispatchName, &dispatchArgs, opts...)
	if err != nil {
		return err
	}
	ctx.Export("dispatchTaskRoleArn", dispatch.TaskRoleArn)
	ctx.Export("dispatchExecutionRoleArn", dispatch.ExecutionRoleArn)
	ctx.Export("dispatchTaskSecurityGroupId", dispatch.TaskSecurityGroupId)
	ctx.Export("airlockSecurityGroupId", broker.AirlockSecurityGroupId)
	ctx.Export("airlockProxyUrl", broker.AirlockProxyUrl)
	return nil
}
```

Set `brokerArgs.Hostname`, `CertificateArn`, `PrivateDns` and `ProfilesSecretArn` before calling the example.
Use distinct component names and IAM paths for each disposable trial.
The Dispatch task role is named `<namePrefix><component name>-task-role` under `iamPath`, which defaults to `/<component name>/`.
The broker compares the exact ARN from that formula and can create its proxy before the task role exists.
If the broker also calls Dispatch for project access, configure its HTTPS URL from the chosen DNS name.
Dispatch then consumes the broker's outputs, and its ECS service waits for both rules between the task and NLB groups.
For other clients, the broker's optional `airlock.clientSecurityGroupIds` adds ingress on 13381.
For the same Dispatch task group, let a single component manage that ingress rule.

| Resource | Permission |
| --- | --- |
| Dispatch task security group | TCP egress on 13381 to the Airlock NLB group. |
| Airlock NLB security group | TCP ingress on 13381 from Dispatch's group and TCP egress on 13381 to the broker task group. |
| Broker task security group | TCP ingress on 13381 from the NLB group. API ingress on 13380 comes from the ALB group. |
| Dispatch ECS task role | Mints the AWS identity token for the broker's configured audience. The broker binds that exact role to `dispatch-writer`, and each profile determines the granted upstream requests. |
| Dispatch ECS execution role | Reads the certificate-only secret. With `airlock.caCertificateKmsKeyArn` it can call `kms:Decrypt` on that key through `secretsmanager.<region>.amazonaws.com` with `kms:EncryptionContext:SecretARN` equal to the exact certificate secret ARN. Omit the key input for `aws/secretsmanager`. |
| Broker ECS task role | Reads the profiles, signing files and any release roots secret. `fileKmsKeyArns` authorizes their decrypt through regional Secrets Manager with the exact file secret ARNs as the allowed encryption contexts. |

The customer-managed key's policy and the relevant workload boundaries must permit these identity policies.
Keep the signing key and profiles outside Dispatch's secret grants. [AWS Secrets Manager encryption contexts](https://docs.aws.amazon.com/secretsmanager/latest/userguide/security-encryption.html#security-encryption-encryption-context)

### Sandbox controls

1. Run `pulumi preview --diff` and apply the sandbox stack.
   Compare `pulumi stack output dispatchTaskRoleArn` with the broker's `dispatch-writer` binding.
   From a task with the Dispatch security group, set `AIRLOCK_PROXY_URL` to `pulumi stack output airlockProxyUrl` and `AIRLOCK_CA_FILE` to the path to the trial CA certificate. Run this probe.

   ```sh
   curl --silent --show-error --noproxy '' --max-time 5 \
     --proxy "$AIRLOCK_PROXY_URL" --proxy-cacert "$AIRLOCK_CA_FILE" \
     --output /dev/null --write-out '%{http_connect}\n' https://api.github.com/
   ```

   Expect HTTP 407 at CONNECT.
   From a task with a different, unlisted security group in the same VPC, repeat the request and expect a connection failure with no HTTP response.
2. Use Dispatch's Airlock client to request a profile for a trial-only upstream and check that the upstream receives the substituted credential.
   Repeat with a route outside the profile and with a different AWS role on the same network.
   Record the success and refusals without logging credential values.
   In the split-root case, use an Airlock grant in direct proxy mode with an application that verifies HTTPS through the proxy.
   Check that it reaches the upstream with both roots, then issue a grant without the endpoint root and confirm the connection stops at TLS before CONNECT.
3. For the certificate key, test decrypt through Secrets Manager for the exact certificate ARN.
   Repeat with another secret under that key and with the `kms:ViaService` context omitted, using AWS Identity and Access Management (IAM) policy simulation for those two cases.
   In the disposable stack, withdraw only Dispatch's execution-role decrypt permission and start a new Dispatch task.
   The task must fail to load the certificate secret. Restore the permission and observe a new task load it.
4. Start a fresh broker task in a disposable deployment whose profiles file is `{"profiles":[]}`.
   Run `aws elbv2 describe-target-health --target-group-arn "$API_TARGET_GROUP_ARN"` and repeat with the Airlock target group's ARN.
   Compare entries for the same task IP. Its API target must become healthy and its Airlock target must fail the TCP probe.
   Restore the proxy profiles and confirm both targets become healthy. [NLB health checks](https://docs.aws.amazon.com/elasticloadbalancing/latest/network/target-group-health-checks.html)

## Rollout and alarms

Set `replicas: 2` in load-balanced mode to keep two ready tasks and add at most one during a rollout.
A larger service keeps its configured minimum ready count and may use up to 150 percent of that count during deployment.
The Application Load Balancer evaluates `/healthz` for readiness.
The ECS container check uses `/livez` on `127.0.0.1:13382`.
The task allows 100 seconds from the stop signal, or 120 seconds with the NATS callout.
The load balancer's separate target deregistration delay is 90 seconds.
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
| `refusal-rate` | Produce at least 21 refused answers within 15 minutes across the private API and Airlock. Use signed trial calls for a missing secret or account. Pending approvals (`REQUEST_PENDING`) and invalid proxy credentials (`PROXY_CREDENTIAL_INVALID`) are excluded. |
| `pending-requests` | Produce at least 21 `REQUEST_PENDING` answers within 15 minutes on the private API or Airlock. Confirm that the pending alarm opens and that these answers do not affect `refusal-rate`. |
| `stale-policy` | In a disposable trial, deny one replica's secret namespace refresh while it can still reach PostgreSQL. The alarm opens after three breaching periods. A period breaches when any reporting replica has a policy age of at least 600 seconds, has not validated its policy, or when no replica reports a policy sample. It clears when at least one replica reports and every reporting replica is fresh. |
| `broker-unavailable` | Scale the trial service to zero for 15 minutes and observe the alarm and its recovery after restoring the desired count. In Tailnet mode the existing `no-running-task` alarm should also fire when enabled. |
| Existing `broker-unhealthy-targets` and `broker-no-healthy-targets` | Take readiness away from a registered trial target and observe the first alarm. Take away every healthy target, or remove all registrations, and observe the second. Returning a ready task should clear both. |
| `broker-failed-answers` in load-balanced mode or `broker-5xx` in Tailnet mode | During a controlled dependency failure, produce at least six failed private API or Airlock answers within five minutes while `/healthz` still answers. Restore the dependency and confirm the alarm clears. |
| Existing `broker-5xx` in load-balanced mode | During a controlled dependency failure, make a request through the load balancer return a target-generated 5xx. Restore the dependency and confirm the load balancer alarm clears. |
| `outbound-role-token-stale` | In a disposable deployment with outbound role tokens, deny `sts:GetWebIdentityToken` long enough that a file expires and three periods breach. Check that the task remains available for its usual routes while the outbound call fails. Restore the grant and retry through the same running task. |
| Existing `backup-dump-absent` | Verify one backup object can be restored to an isolated PostgreSQL database. To drive the alarm, suppress dump uploads for a full alarm window and then restore the schedule. The Aurora capacity alarm measures database use independently of the backup. |
| Existing Aurora `acu-saturated` | On the disposable Aurora cluster, run a sustained test workload until the AWS/RDS `ACUUtilization` metric is at or above 90 percent for three of four 15-minute periods. Stop the workload and confirm the capacity alarm clears. |

For the database outage trial, ECS may replace targets judged unhealthy by its load balancer even when the container liveness probe still answers.
Read ECS service events and the separate readiness and liveness results when diagnosing a replacement.

The component gives each task a writable volume at `/run/broker-process` and sets `BROKER_PROCESS_LOCK_DIR` to that path.
A broker container that restarts in the same task can read its predecessor's lock file. A replacement task gets a separate volume.
An unpinned task using an older image that lacks `envoy-infra ecs-task-arn` starts with its container hostname.
When the image supports the command, the broker starts only after it reads the full ECS task ARN from task metadata.

## Change a policy generation

First roll out an image containing both an `envoy-broker` that supports policy activation and `envoy-infra ecs-task-arn`.
Pin `profilesSecretVersionId` to the currently committed profiles.
Verify that the replacement tasks pass their load balancer checks and serve the current policy before staging the next generation.
Keep the active version available throughout the rollout.

Set `policyActivation.candidateProfiles` to the next profiles file's `secretArn` and immutable `versionId`.
Set `policyActivation.candidateSettings` in the same form if the candidate has its own settings file.
To enable browser sign-in in the candidate, leave active sign-in unset and supply the issuer, client ID, domain and pinned `secretVersion` under `policyActivation.candidateSignIn`.
Set optional `deviceAudience`, `workspaceDomains` and `sessionSeconds` in that same object.
The component's `googleOidcAudience` and `googleVmServices` also configure machine identity for the serving generation.
Set `BROKER_SIGNIN` to `""` in the candidate settings.
To disable it, keep the active sign-in inputs and set `BROKER_SIGNIN` to `"off"` in the candidate settings.
To stage a separate Airlock intermediate, pin `policyActivation.candidateAirlockCa.certificateSecretVersion` and `.keySecretVersion`. Issue both for the candidate under the current trust root.
Leave `policyActivation.request` unset for this apply.
Replacement tasks serve the committed policy while preparing the candidate.
The file initializer reads the named versions into separate files under a read-only broker mount and refuses startup if a version cannot be read.

Use the same `envoy-broker` binary for the checks. Run its database commands from a private host that can reach Aurora, with `BROKER_DATABASE_URL` set for `agent_secrets_broker`, the RDS CA, and the AWS credentials allowed to connect as that user.
Run `envoy-broker policy-addresses --json` to get the recorded origins and the prepared generation, profile digest and configuration digest of each process.
Check the profile digest against the mounted bytes from the version-pinned AWS CLI read with `--query SecretString --output text`, including its trailing newline.
Use `envoy-broker policy-config settings` to list the policy inputs and `envoy-broker policy-config descriptor --settings-json <file>` to compute the configuration digest from the rendered deployment settings.
To promote browser sign-in, copy the candidate issuer, client ID and domain to `signInIssuer`, `signInClientId` and `signInDomain`, and its secret ARN and version ID to `signInClientSecretArn` and `signInClientSecretVersionId`.
Copy `deviceAudience`, `workspaceDomains` and `sessionSeconds` to `signInDeviceAudience`, `signInWorkspaceDomains` and `signInSessionSeconds` when set.
The broker's initializer reads that exact version. Include the key in `fileKmsKeyArns` if it uses customer-managed encryption.
To disable browser sign-in, omit the active sign-in inputs in the promoted configuration.
For a candidate Airlock pair, use `airlock.caCertificateSecretArn` and `airlock.caKeySecretArn` for the promoted inputs. The initializer reads `AWSCURRENT` on those ARNs, and Dispatch reads the certificate by ARN.
Compare a SHA-256 digest of each `AWSCURRENT` read with a digest of the corresponding staged, version-pinned read using the same output format. Avoid printing the secret values.
If the digests differ, write the exact staged bytes to separate secrets for the promoted pair, then verify their `AWSCURRENT` values. Keep the earlier secrets and version labels available for rollback.
Verify that Dispatch trusts the root of the promoted signing chain before activating it. The staged intermediate should use the same root as the serving generation.
Render the candidate as the active policy for this check too. Before publishing a request, verify that the rendered active-only task reproduces the candidate's configuration digest and effective authorization settings at each origin.
Check the account bindings, issuers, audiences, and private proxy destinations in `accessSettings` as well as the configuration descriptor. For example, matching service names alone does not establish matching `BROKER_SERVICES` account bindings. [Authorization settings](../../internal/cipher/config/policyinputs.go)

Prepare one activation request with `request_version: 1`, a unique `request_id`, the decimal `generation` as a string, `profile_file_digest`, `configuration_digest`, and all recorded broker origins in `addresses`.
The request's `apply` object records `repository`, `commit`, `workflow_run` and `attempt` as strings.
Run `envoy-broker policy-addresses --json --prepared-for <request-file>` and require `prepared: true`.
Match its process inventory to the Elastic Container Service tasks and the application target group, plus the Airlock target group when enabled.
Each inventory process has its own ID and identifies its task by the full task ARN.
Activation waits for every process that can still answer to hold the exact candidate or to have finished draining.
A missing task or an expired heartbeat alone leaves the process in the activation check.

Once the candidate is prepared, set `policyActivation.request` to the exact activation request's `secretArn` and `versionId` and apply again.
Keep the active and candidate versions pinned during this apply.
Read the committed revision with `envoy-broker policy-activation --request-file <request-file>` and confirm adoption with `envoy-broker policy-addresses --served <request-file>`.
In the next apply, set `profilesSecretArn` and `profilesSecretVersionId` to the committed candidate and use the ordinary inputs from the active-only preflight, including the promoted sign-in and Airlock references when configured.
Remove `policyActivation` in that apply and keep the staging versions available until the new tasks serve the committed policy.
In that apply, use `rollbackPolicySecretArns` for any file secrets used only by previous task definitions eligible for rollback.
Keep their keys in `fileKmsKeyArns` when they use customer-managed encryption.
Remove those rollback grants and secret versions once the deployment can no longer roll back to a task definition that reads them.

## Remove a trial

Set `disposable: true` when creating a separate trial stack. Keep the normal database and backup protections on stacks with data to retain.
Read back the trial backups and preserve the receipts before teardown.
Run `pulumi destroy --stack <trial-stack> --preview-only --diff`, verify that the deletion list contains only trial resources, then run `pulumi destroy --stack <trial-stack>`.
Remove any certificates, secret versions, and DNS entries you made separately for the trial by their recorded identifiers.
