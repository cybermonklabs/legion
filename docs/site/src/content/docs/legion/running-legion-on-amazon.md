---
title: Running Legion on Amazon EKS
description: Prepare an Amazon EKS cluster and its worker nodes for Legion's Agent Substrate microVMs.
sidebar:
  order: 5
---

Prepare an Amazon Elastic Kubernetes Service (EKS) cluster and verify its microVM workers before deploying Legion.
Deploy Legion when your release supports Agent Substrate on EKS and its cache and startup probes can run on the cluster.
Deploy Dispatch, the Envoy listener and message servers, and the secrets broker with the Amazon components.
Use private subnets with routes to those services, to PostgreSQL, and to the registries that serve the images.

## Create the EKS cluster

Install the AWS CLI, `eksctl`, Helm, and `kubectl`.
Use AWS credentials for the account that owns the cluster.
Create three AWS Identity and Access Management (IAM) roles before running `eksctl`.
Use the role path and permissions boundary required by your account.
Reference the existing roles by their full Amazon Resource Names (ARNs), including any path.

| Role | Trusted service | AWS managed policies |
| --- | --- | --- |
| Cluster | `eks.amazonaws.com` | `AmazonEKSClusterPolicy` |
| Managed nodes | `ec2.amazonaws.com` | `AmazonEKSWorkerNodePolicy`, `AmazonEC2ContainerRegistryPullOnly` |
| VPC Container Network Interface (CNI) | `pods.eks.amazonaws.com` | `AmazonEKS_CNI_Policy` |

Allow each trusted service `sts:AssumeRole`.
For the CNI role, also allow `sts:TagSession` and scope the trust to the cluster and the `kube-system/aws-node` service account.
[EKS Pod Identity role trust](https://docs.aws.amazon.com/eks/latest/userguide/pod-id-role.html)

Save this as `eks.yaml` and substitute your role ARNs, region, availability zones, VPC address range, and operator network CIDR.
The example creates a dedicated Virtual Private Cloud (VPC) with a private subnet and a NAT gateway in each selected availability zone.
To use an existing VPC, omit `availabilityZones`, `vpc.cidr`, and `vpc.nat`.
Set `vpc.id` and list the private subnet IDs by zone under `vpc.subnets.private`.
[Existing VPC configuration](https://docs.aws.amazon.com/eks/latest/eksctl/vpc-configuration.html#_use_existing_vpc_other_custom_configuration)
Use at least two zones, with outbound routes and enough addresses for the nodes, the pods, and the CNI add-on's pool of spare addresses.
[VPC CNI subnet sizing](https://docs.aws.amazon.com/eks/latest/best-practices/vpc-cni.html)
Allow the EKS API from the operator's network and keep the private endpoint available to nodes.
Choose Kubernetes 1.37 or later and check that the cluster serves the certificate APIs that Agent Substrate uses.
The `system` node group runs the daemon and Kubernetes add-ons.

```yaml
apiVersion: eksctl.io/v1alpha5
kind: ClusterConfig
metadata:
  name: legion
  region: us-west-2
  version: '1.37'
availabilityZones: [us-west-2a, us-west-2b]
iam:
  serviceRoleARN: arn:aws:iam::111122223333:role/workloads/legion-eks-cluster
vpc:
  cidr: 10.20.0.0/16
  nat:
    gateway: HighlyAvailable
  clusterEndpoints:
    publicAccess: true
    privateAccess: true
  publicAccessCIDRs: [192.0.2.10/32]
managedNodeGroups:
  - name: system
    instanceType: m8i.xlarge
    privateNetworking: true
    minSize: 1
    desiredCapacity: 2
    maxSize: 2
    iam:
      instanceRoleARN: arn:aws:iam::111122223333:role/workloads/legion-eks-node
addons:
  - name: eks-pod-identity-agent
  - name: vpc-cni
    configurationValues: '{"enableNetworkPolicy":"true"}'
    podIdentityAssociations:
      - namespace: kube-system
        serviceAccountName: aws-node
        roleARN: arn:aws:iam::111122223333:role/workloads/legion-eks-cni
```

For a node role at the root IAM path (`role/ROLE_NAME`), create the cluster and the `system` node group together.

```sh
eksctl create cluster --config-file eks.yaml --kubeconfig ./legion.kubeconfig
```

For a node role under a named IAM path, create the control plane and add-ons first.
`eksctl` removes the path from a precreated node role when it sends the managed node group to CloudFormation.
The EKS API accepts the full role ARN.

```sh
eksctl create cluster --config-file eks.yaml --kubeconfig ./legion.kubeconfig --without-nodegroup
aws cloudformation describe-stacks --region us-west-2 --stack-name eksctl-legion-cluster \
  --query "Stacks[0].Outputs[?OutputKey=='SubnetsPrivate'].OutputValue | [0]" --output text
```

Set `PRIVATE_SUBNET_A` and `PRIVATE_SUBNET_B` to the two private subnet IDs from the output.
Set `NODE_ROLE_ARN` to the full ARN of the managed node role.

```sh
aws eks create-nodegroup --region us-west-2 --cluster-name legion --nodegroup-name system \
  --node-role "$NODE_ROLE_ARN" --subnets "$PRIVATE_SUBNET_A" "$PRIVATE_SUBNET_B" \
  --ami-type AL2023_x86_64_STANDARD --instance-types m8i.xlarge --disk-size 80 \
  --scaling-config minSize=1,desiredSize=2,maxSize=2
aws eks wait nodegroup-active --region us-west-2 --cluster-name legion --nodegroup-name system
```

```sh
export KUBECONFIG="$PWD/legion.kubeconfig"
kubectl get --raw /apis/certificates.k8s.io/v1
```

Check that the last command lists `podcertificaterequests` and `clustertrustbundles`.

## Add microVM worker nodes

Use an EKS managed node group with a Linux Amazon EC2 instance type that exposes hardware virtualization to the instance.
Check the instance type in your region before you make the group.
[EC2 nested virtualization](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/amazon-ec2-nested-virtualization.html)

```sh
aws ec2 describe-instance-types --region us-west-2 --instance-types m8i.2xlarge \
  --query 'InstanceTypes[].ProcessorInfo.SupportedFeatures' --output json
```

Confirm the output includes `nested-virtualization`.
Create an EC2 launch template for this node group.
The example uses an Intel `m8i.2xlarge` with four cores and two threads per core.
For a different instance type, use its own numbers.

```sh
aws ec2 create-launch-template --region us-west-2 --launch-template-name legion-substrate \
  --launch-template-data '{"InstanceType":"m8i.2xlarge","CpuOptions":{"CoreCount":4,"ThreadsPerCore":2,"NestedVirtualization":"enabled"},"MetadataOptions":{"HttpTokens":"required","HttpPutResponseHopLimit":1}}' \
  --query 'LaunchTemplate.LaunchTemplateId' --output text
```

For a node role at the root IAM path, copy `eks.yaml` to `microvm-nodes.yaml`.
Replace `managedNodeGroups` in the copy with the block below and supply the launch template ID from the command.
Keep the cluster name, region, and VPC settings.
Use the same node role ARN as the `system` group.

```yaml
managedNodeGroups:
  - name: substrate-microvm
    amiFamily: AmazonLinux2023
    privateNetworking: true
    minSize: 1
    desiredCapacity: 2
    maxSize: 2
    launchTemplate:
      id: lt-0123456789abcdef0
      version: '1'
    iam:
      instanceRoleARN: arn:aws:iam::111122223333:role/workloads/legion-eks-node
    labels:
      workload.example.com/pool: substrate-microvm
    taints:
      - key: ate.dev/sandboxClass
        value: microvm
        effect: NoSchedule
```

```sh
eksctl create nodegroup --config-file microvm-nodes.yaml
```

For a node role under a named IAM path, set `MICROVM_LAUNCH_TEMPLATE_ID` to the ID from the launch template command and reuse the managed node role and private subnet IDs.

```sh
aws eks create-nodegroup --region us-west-2 --cluster-name legion --nodegroup-name substrate-microvm \
  --node-role "$NODE_ROLE_ARN" --subnets "$PRIVATE_SUBNET_A" "$PRIVATE_SUBNET_B" \
  --ami-type AL2023_x86_64_STANDARD --scaling-config minSize=1,desiredSize=2,maxSize=2 \
  --launch-template "id=$MICROVM_LAUNCH_TEMPLATE_ID,version=1" \
  --labels 'workload.example.com/pool=substrate-microvm' \
  --taints key=ate.dev/sandboxClass,value=microvm,effect=NO_SCHEDULE
aws eks wait nodegroup-active --region us-west-2 --cluster-name legion --nodegroup-name substrate-microvm
```

Check that the microVM nodes are ready.

```sh
kubectl wait --for=condition=Ready node -l workload.example.com/pool=substrate-microvm --timeout=5m
kubectl get nodes -l workload.example.com/pool=substrate-microvm
```

The Substrate node agent tolerates the `ate.dev/sandboxClass` taint.
After installing it, check that the selected nodes advertise the `ate.dev/kvm` device.
Set the matching node selector and taint toleration in `WorkerPool.spec.template` and select that worker pool from the Legion actor templates.

```yaml
sandboxClasses:
  - name: microvm
    configRef:
      name: microvm
template:
  nodeSelector:
    workload.example.com/pool: substrate-microvm
  tolerations:
    - key: ate.dev/sandboxClass
      operator: Equal
      value: microvm
      effect: NoSchedule
```

The worker pod runs on EC2 and starts the agent inside a KVM microVM.
Leave the worker pod on the node's standard runtime so Substrate can use the host's KVM device.

If you use Karpenter for a worker pool, set `NodePool.spec.limits.cpu` and `NodePool.spec.limits.memory` in the pool manifest.
Keep the label and taint on `spec.template` of the pool that supplies KVM-capable nodes.
Choose limits that fit the instance sizes and allow at least one node for each zone that holds a workspace disk.
For example, `cpu: '64'` and `memory: 256Gi` allow about eight of the example nodes.
Karpenter counts whole nodes, and a rapid scale-out can briefly exceed a limit.
[Karpenter NodePools](https://karpenter.sh/docs/concepts/nodepools/#speclimits)

## Provision workspace storage

Create an EKS Pod Identity role for the Amazon Elastic Block Store (EBS) Container Storage Interface (CSI) add-on.
Attach `AmazonEBSCSIDriverPolicyV2` to that role and associate it with `kube-system/ebs-csi-controller-sa`.
Use the add-on settings that AWS documents for a cluster on EC2 managed nodes.
[EBS CSI add-on](https://docs.aws.amazon.com/eks/latest/userguide/ebs-csi.html)

```sh
aws eks create-addon --region us-west-2 --cluster-name legion --addon-name aws-ebs-csi-driver \
  --pod-identity-associations serviceAccount=ebs-csi-controller-sa,roleArn=arn:aws:iam::111122223333:role/example-ebs-csi
aws eks wait addon-active --region us-west-2 --cluster-name legion --addon-name aws-ebs-csi-driver
```

Create the StorageClass below with `kubectl apply -f legion-workspace-gp3.yaml`.
The volume binds after the first consumer has a node, so the disk and the worker are in the same availability zone.
A replacement that keeps its claim uses the existing disk.
When Legion deletes a workspace claim, the `Delete` reclaim policy deletes its EBS volume.
Use a separate StorageClass with reclaim policy `Retain` for a PostgreSQL disk that must survive claim deletion.
Actor snapshots use Amazon S3.
A CSI volume attached directly to an actor also needs a driver configured for the [Substrate CSI interface](https://github.com/sjawhar/substrate/blob/7da0180f37a4180f529e90a0ab218760eef85259/docs/guides/csi-deployment.md).

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: legion-workspace-gp3
provisioner: ebs.csi.aws.com
reclaimPolicy: Delete
volumeBindingMode: WaitForFirstConsumer
parameters:
  type: gp3
  encrypted: 'true'
```

Set the storage class in the Legion daemon's configuration.

```yaml
runtime:
  kubernetes:
    storage_class: legion-workspace-gp3
```

## Install Agent Sandbox where the release uses it

For a release that still uses Kubernetes Agent Sandbox for its cache or image probes, install the core controller and CustomResourceDefinition before starting the daemon.

```sh
kubectl apply -f https://github.com/kubernetes-sigs/agent-sandbox/releases/download/v1.0.3/sandbox.yaml
kubectl wait --for=condition=Established crd/sandboxes.agents.x-k8s.io --timeout=2m
kubectl rollout status deployment/agent-sandbox-controller -n agent-sandbox-system --timeout=5m
```

If the cache or startup image probe selects the `gvisor` RuntimeClass, give those supporting pods a managed node group with a compatible runtime.
Use a launch template with a custom EKS-optimized Amazon Linux 2023 image that includes `runsc` and `containerd-shim-runsc-v1`.
[gVisor installation](https://gvisor.dev/docs/user_guide/install/)
Supply the cluster's `nodeadm` bootstrap settings in the launch template user data.
[Custom images and bootstrap on EKS](https://docs.aws.amazon.com/eks/latest/userguide/launch-templates.html#launch-template-custom-ami)
In `NodeConfig.spec.containerd.config`, add the TOML stanza for handler `runsc` with runtime type `io.containerd.runsc.v1`.
Use the stanza for the image's containerd version so `nodeadm` can merge it with the EKS defaults.
[Configure gVisor with containerd](https://gvisor.dev/docs/user_guide/containerd/quick_start/) · [NodeConfig reference](https://awslabs.github.io/amazon-eks-ami/nodeadm/doc/api/#containerdoptions)
Create a RuntimeClass named `gvisor` with `handler: runsc` and set its `scheduling.nodeSelector` to a label on the supporting node group.
Ensure Legion's node selector also allows those nodes.
[RuntimeClass scheduling](https://kubernetes.io/docs/concepts/containers/runtime-class/#scheduling)
Before starting Legion, run a test pod with `runtimeClassName: gvisor` and verify that it starts on the supporting node group.
Use the separate Agent Substrate microVM group for the agents.

## Install Agent Substrate

Use the Agent Substrate source revision supported by your Legion build.
For the revision below, publish its component images to a registry that your EKS nodes can pull from.
Use the same source for the Helm chart and for `kubectl-ate`.
[Build and release the Substrate images](https://github.com/sjawhar/substrate/blob/7da0180f37a4180f529e90a0ab218760eef85259/docs/dev/releasing.md#release-images)

```sh
git clone https://github.com/sjawhar/substrate.git
cd substrate
git checkout --detach 7da0180f37a4180f529e90a0ab218760eef85259
```

Create two private S3 buckets in the cluster's region.
Reserve a prefix in one for snapshots and keep the guest assets in the other.
Create separate EKS Pod Identity roles for `ate-system/ate-api-server` and `ate-system/atelet`.
Allow both to list the snapshot prefix and read, write and delete its objects.
Give `atelet` read access to `microvm-assets/` in the asset bucket and permission to abort incomplete snapshot uploads.
Create the associations before starting the pods.
[Associate roles with service accounts](https://docs.aws.amazon.com/eks/latest/userguide/pod-id-association.html)

```sh
aws eks create-pod-identity-association --cluster-name legion --region us-west-2 \
  --namespace ate-system --service-account ate-api-server --role-arn "$SUBSTRATE_API_ROLE"
aws eks create-pod-identity-association --cluster-name legion --region us-west-2 \
  --namespace ate-system --service-account atelet --role-arn "$SUBSTRATE_NODE_ROLE"
```

Stage the four AMD64 guest files from the pinned Kata and Cloud Hypervisor releases before creating a WorkerPool.
Run this in the Substrate checkout with `SUBSTRATE_ASSET_BUCKET` set to the asset bucket's name and `yq` v4 installed.

```bash
set -euo pipefail
: "${SUBSTRATE_ASSET_BUCKET:?Set the name of the S3 guest-assets bucket}"
asset_dir=$(mktemp -d)
kata=https://github.com/kata-containers/kata-containers/releases/download/4.4.0
curl -fLsS "$kata/kata-static-substrate-4.4.0-amd64.tar.zst" -o "$asset_dir/guest.tar.zst"
curl -fLsS "$kata/kata-static-4.4.0-amd64.tar.zst" -o "$asset_dir/tools.tar.zst"
curl -fLsS https://github.com/cloud-hypervisor/cloud-hypervisor/releases/download/v53.1/cloud-hypervisor-static \
  -o "$asset_dir/cloud-hypervisor"
mkdir "$asset_dir/guest"
tar --zstd -xf "$asset_dir/guest.tar.zst" -C "$asset_dir/guest"
tar --zstd -xf "$asset_dir/tools.tar.zst" -C "$asset_dir" ./opt/kata/libexec/virtiofsd
guest_dir="$asset_dir/guest/opt/kata/share/kata-containers"
manifest=manifests/ate-install/sandboxconfig-microvm.yaml.tmpl
asset_version=$(yq -er '.spec.defaultVersion' "$manifest")
export asset_version

upload_asset() {
  local entry=$1 file=$2 digest
  export entry
  digest=$(yq -er '.spec.versions[] | select(.name == strenv(asset_version)) | .assets.amd64[strenv(entry)].sha256' "$manifest")
  printf '%s  %s\n' "$digest" "$file" | sha256sum -c -
  aws s3 cp --only-show-errors "$file" "s3://$SUBSTRATE_ASSET_BUCKET/microvm-assets/amd64/$digest"
}

upload_asset cloud-hypervisor "$asset_dir/cloud-hypervisor"
upload_asset virtiofsd "$asset_dir/opt/kata/libexec/virtiofsd"
upload_asset kata-kernel "$guest_dir/vmlinux.container"
upload_asset kata-image "$guest_dir/kata-containers-substrate.img"
```

Create the `ate-system` namespace before creating the Substrate PostgreSQL Secrets.

```sh
kubectl create namespace ate-system --dry-run=client -o yaml | kubectl apply -f -
```

Provision a PostgreSQL database for the Substrate control plane and create the two connection Secrets following the [chart's PostgreSQL setup](https://github.com/sjawhar/substrate/blob/7da0180f37a4180f529e90a0ab218760eef85259/charts/substrate/README.md#postgresql-setup).
Use `sslmode=verify-full` with PostgreSQL's native hostname and trusted CA for an external database.

Save the following as `substrate-eks.yaml`.
Use your published image repository and tag, S3 bucket names, region, and externally reachable HTTPS actor issuer.
The snapshot location uses the chart's `gs://` spelling for both storage backends.
`ATE_STORAGE_BACKEND` selects which service receives the snapshot operations.
The router admits the `ate-system/atenet-client` service account used by the counter proxy.

```yaml
atenetDataPlane: agentgateway
image:
  registry: registry.example.com
  repository: substrate
  tag: v1.2.0-eks
bootstrap:
  createKeyPools: true
  createAuthConfig: true
ateApi:
  actorJWTIssuer: https://actors.example.com
  snapshotLocation: gs://example-substrate-snapshots/actors/
atenetRouter:
  ingressAllowedSPIFFEIDs:
    - spiffe://cluster.local/ns/ate-system/sa/atenet-client
sandboxConfigs:
  gvisor:
    enabled: false
  microvm:
    enabled: true
    assetBucket: s3://example-substrate-assets
objectStorePlugin:
  extraEnv:
    - name: ATE_STORAGE_BACKEND
      value: s3
    - name: AWS_REGION
      value: us-west-2
```

For private Amazon Elastic Container Registry (ECR) actor images, configure the registry credential provider that `atelet` invokes when it prepares an actor's root filesystem.
The kubelet's ability to pull the `atelet` and worker pod images covers a separate image pull.
On the Amazon Linux 2023 EKS node image, use the node's `ecr-credential-provider` executable.
Add this block to `substrate-eks.yaml` and set `matchImages` to your account's registry and actor image repository prefix.
Grant the `atelet` Pod Identity role `ecr:GetAuthorizationToken` and grant `ecr:BatchGetImage` and `ecr:GetDownloadUrlForLayer` on the actor image repositories.
[Using IAM with Amazon ECR](https://docs.aws.amazon.com/AmazonECR/latest/userguide/security-iam.html)

```yaml
atelet:
  imageCredentialProviderBinDir: /etc/eks/image-credential-provider
  imageCredentialProviderConfigYAML: |
    apiVersion: kubelet.config.k8s.io/v1
    kind: CredentialProviderConfig
    providers:
      - name: ecr-credential-provider
        matchImages:
          - 111122223333.dkr.ecr.us-west-2.amazonaws.com/substrate
        defaultCacheDuration: 1h
        apiVersion: credentialprovider.kubelet.k8s.io/v1
        env:
          - name: AWS_EC2_METADATA_DISABLED
            value: "true"
```

```sh
helm upgrade --install substrate ./charts/substrate -f substrate-eks.yaml \
  --namespace ate-system --create-namespace --wait --wait-for-jobs --timeout 15m
kubectl -n ate-system rollout status deployment/ate-api-server --timeout=5m
kubectl -n ate-system rollout status daemonset/atelet --timeout=5m
kubectl get nodes -l workload.example.com/pool=substrate-microvm \
  -o custom-columns='NODE:.metadata.name,KVM:.status.allocatable.ate\.dev/kvm'
```

Use two distinct nodes that report nonzero `ate.dev/kvm` capacity to test restoring the same actor on another node.
Set `NODE_A` and `NODE_B` to their names, and set `WORKER_IMAGE` and `COUNTER_IMAGE` to the published microVM worker and demo counter images from the pinned Substrate revision.
Run these commands from the Substrate checkout with `kubectl-ate`, `yq` v4, and `jq` installed.

```bash
set -euo pipefail
test "$NODE_A" != "$NODE_B"
space=ate-demo-counter-microvm
kubectl wait --for=condition=Established crd/workerpools.ate.dev --timeout=2m
kubectl get sandboxconfig microvm \
  -o custom-columns='NAME:.metadata.name,CLASS:.spec.sandboxClass,VERSION:.spec.defaultVersion'
kubectl create namespace "$space" --dry-run=client -o yaml | kubectl apply -f -
for placement in "counter-on-node-0=$NODE_A" "counter-on-node-1=$NODE_B"; do
  POOL="${placement%%=*}" NODE="${placement#*=}" WORKER_IMAGE="$WORKER_IMAGE" \
    yq e 'select(.kind == "WorkerPool") |
      .metadata.name = strenv(POOL) |
      .spec.replicas = 1 |
      .spec.workerImage = strenv(WORKER_IMAGE) |
      .spec.template.nodeSelector = {"workload.example.com/pool":"substrate-microvm", "kubernetes.io/hostname":strenv(NODE)} |
      .spec.template.tolerations = [{"key":"ate.dev/sandboxClass", "operator":"Equal", "value":"microvm", "effect":"NoSchedule"}]' \
    demos/counter/counter-microvm.yaml.tmpl | kubectl apply -f -
done
kubectl -n "$space" wait --for=jsonpath='{.status.readyReplicas}'=1 \
  workerpool/counter-on-node-0 workerpool/counter-on-node-1 --timeout=5m
kubectl -n "$space" get pods -o wide
kubectl ate create atespace "$space"
COUNTER_IMAGE="$COUNTER_IMAGE" yq e '.containers[0].image = strenv(COUNTER_IMAGE)' \
  demos/counter/counter-microvm-template.yaml.tmpl | kubectl ate create actor-template -f -
kubectl ate create actor eks-counter -a "$space" --template counter-microvm
```

Check that each demo worker is on its assigned node.
Run the proxy in a separate terminal with the same kubeconfig.

```sh
kubectl ate proxy actor eks-counter -a ate-demo-counter-microvm 8000:80
```

After `/readyz` succeeds, send one `POST` and check that all three counters read `1`.
Record the actor's worker assignment and stop the proxy before suspending the actor.

```sh
curl --fail http://127.0.0.1:8000/readyz
curl --fail -X POST http://127.0.0.1:8000/
kubectl ate get actor eks-counter -a ate-demo-counter-microvm -o json > counter-first.json
```

Suspend synchronously and read back the completed memory snapshot from S3.
Then scale down the demo pool named in the saved assignment and wait for its old worker to exit.

```sh
kubectl ate suspend actor eks-counter -a ate-demo-counter-microvm --mode=sync
kubectl ate get actor eks-counter -a ate-demo-counter-microvm -o json > counter-suspended.json
snapshot=$(jq -er '.status.snapshots[] |
  select(.fidelity == "SNAPSHOT_FIDELITY_MEMORY" and .durableSnapshot.state == "SNAPSHOT_STORAGE_STATE_COMPLETED") |
  .durableSnapshot.object.snapshotUri' counter-suspended.json)
snapshot=${snapshot%/}
aws s3 cp "s3://${snapshot#gs://}/manifest.json" ./counter-snapshot-manifest.json

source_pool=$(jq -er '.status.workerAssignment.workerPool |
  select(. == "counter-on-node-0" or . == "counter-on-node-1")' counter-first.json)
source_worker=$(jq -er '.status.workerAssignment.workerPod' counter-first.json)
kubectl -n ate-demo-counter-microvm patch "workerpool/$source_pool" \
  --type=merge -p '{"spec":{"replicas":0}}'
kubectl -n ate-demo-counter-microvm wait --for=delete "pod/$source_worker" --timeout=3m
```

Restart the same proxy, wait for `/readyz`, and send a second `POST`.
The proxy request wakes the actor on the remaining pool.
Check that all three counters now read `2` and that the actor is running on the other microVM node.

```sh
curl --fail http://127.0.0.1:8000/readyz
curl --fail -X POST http://127.0.0.1:8000/
source_node=$(jq -er '.status.workerAssignment.nodeName' counter-first.json)
kubectl ate get actor eks-counter -a ate-demo-counter-microvm -o json |
  jq -er --arg source "$source_node" '.status | select(.state == "ACTOR_STATE_RUNNING") |
    .workerAssignment | select(.sandboxRuntime.sandboxClass == "microvm" and .nodeName != $source) | .nodeName'
```

Before enabling actor sign-in, use Amazon deployment components that can configure named OpenID Connect (OIDC) issuers and audiences for the broker, listener, and Dispatch.
Use service binaries that accept named issuer lists and issuer-qualified subjects.
Check that the rendered settings for each service contain the full issuer list and that service's audience.

Route the actor issuer host to `ate-idp-server`.
Make its HTTPS discovery document and signing keys reachable from Dispatch, the broker, and the listener.
Read the EKS cluster's issuer with `aws eks describe-cluster --name legion --region us-west-2 --query cluster.identity.oidc.issuer --output text`.

For the listener and Dispatch, list the Kubernetes and actor issuers as comma-separated `name=https://issuer` entries, for example `eks=https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE,substrate=https://actors.example.com`.
Set each audience to the value the clients request for that service.

| Service | Issuer setting | Audience setting |
| --- | --- | --- |
| Broker | `BROKER_K8S_OIDC_ISSUER` (EKS only) and `BROKER_OIDC_ISSUERS` (actors) | `BROKER_K8S_OIDC_AUDIENCE`, and the audience field of the `BROKER_OIDC_ISSUERS` entry |
| Listener | `ENVOY_OIDC_ISSUER` | `ENVOY_OIDC_AUDIENCE` |
| Dispatch | `DISPATCH_OIDC_ISSUER` | `DISPATCH_OIDC_AUDIENCE` |

The broker's `BROKER_K8S_OIDC_ISSUER` names the EKS issuer alone. Put the actor issuer in `BROKER_OIDC_ISSUERS`, with the claims that name an actor's account and instance, map each actor account to its project and person in `BROKER_OIDC_ACCOUNTS`, and pair the registrar with each actor account in `BROKER_POD_REGISTRARS` ([Accept an OIDC workload issuer](/legion/broker/operate/#accept-an-oidc-workload-issuer)).
The broker refuses to start when both settings name one issuer URL.
With `BROKER_EXCHANGE_K8S_AUDIENCE` set, list the Kubernetes issuer names allowed to exchange tokens in `BROKER_EXCHANGE_K8S_ISSUER`.
Use `<subject>=<issuer name>` entries for projected-token callers in `ENVOY_OIDC_ACCOUNTS` and in Dispatch's service-account route lists.

Configure AWS program and machine identities using the broker documentation for the release that provides those Amazon components.
[Operate the secrets broker](/legion/broker/operate/)

Verify each service with a projected EKS token and an Agent Substrate actor token.
Use the declared audience and an allowed issuer-qualified subject for each request.

Allow the actor to reach Dispatch, the broker, the daemon's secure WebSocket launcher endpoint and the session service.
Give only the runtime components that use the S3 snapshot or cache buckets access to those buckets.

## Send daemon alerts to Amazon SNS

Create a standard topic in Amazon Simple Notification Service (SNS), add a subscription for the receiver, and confirm it where the subscription protocol requires confirmation.
Give the daemon's Kubernetes service account an EKS Pod Identity role with `sns:Publish` on that topic.

```sh
aws sns create-topic --region us-west-2 --name legion-alerts --query TopicArn --output text
```

If the subscriber is an Amazon Simple Queue Service (SQS) queue, allow `sqs:SendMessage` from `sns.amazonaws.com` in the queue policy and restrict `aws:SourceArn` to the topic ARN.
If the subscriber reads `origin` at the top level of the queue message body, set the SNS subscription attribute `RawMessageDelivery` to `true`.
With raw delivery, the queue body is the published alert JSON.
With the default delivery format, the consumer reads the alert JSON from the SNS envelope's `Message` field.
[SNS raw message delivery](https://docs.aws.amazon.com/sns/latest/dg/sns-large-payload-raw-message-delivery.html)

Set `LEGION_ALERT_SNS_TOPIC_ARN` in the daemon deployment to the returned ARN and leave `LEGION_ALERT_TOPIC` unset.
Confirm that the receiver accepts messages with the `legion` origin.
[Alerts](/legion/legion/running-legion/#alerts)

## Use a passwordless Amazon RDS session database

With Agent Sandbox, set `runtime.kubernetes.session_store` to `postgres` and set `session_dsn_secret` to the key that holds the session database's URL in the providers Secret.
[Legion configuration](/legion/legion/running-legion/#legionyaml)

Both `legion config check` and `legion start` refuse `runtime.kubernetes.session_store: rds-iam` on Agent Sandbox.
Passwordless Amazon Relational Database Service (RDS) authentication for the session database requires a Legion release with the Agent Substrate runtime and a session proxy that admits its local peers.

For a Legion release that supports `rds-iam`, enable Identity and Access Management (IAM) database authentication on the RDS PostgreSQL instance or Aurora cluster.
Create a PostgreSQL login for the session store and grant `rds_iam` to it.
Give the login `CONNECT` on the session database and `USAGE, CREATE` on its `public` schema.
When switching an existing session database, grant the IAM login `SELECT`, `INSERT`, `UPDATE`, and `DELETE` on the existing session tables and any companion tables used by your release, or migrate ownership of those tables.
The main session tables are `public.omp_session_files` and `public.omp_session_files_parts`.
Include `public.omp_session_files_ids`, `public.omp_session_files_refs`, and `public.omp_session_files_blobs` if your release uses them.
For password rollback, keep a separate PostgreSQL login with its own grants on the same tables.
Grant `rds_iam` only to the IAM login because RDS gives IAM authentication precedence over password authentication for members of that role.
[RDS IAM database authentication](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.IAMDBAuth.html)

Grant `rds-db:connect` on that database resource ID and login to the process that runs the session proxy.
Keep that role on the proxy's workload identity.
Give the agent access to its own admitted session socket.
Mount the RDS CA bundle in the proxy and use the native writer hostname for both TLS verification and token generation.
For an RDS PostgreSQL instance, use the primary instance endpoint.
For Aurora, use the cluster writer endpoint.
[Aurora writer endpoints](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/Aurora.Endpoints.Cluster.html)
Leave `PGSERVICE` unset in the session proxy.
If the daemon uses a PostgreSQL service file for its own database, set `service` in the daemon's connection string.

```yaml
runtime:
  kubernetes:
    session_store: rds-iam
    session_database:
      host: sessions.example-instance.us-west-2.rds.amazonaws.com
      port: 5432
      region: us-west-2
      name: legion_sessions
      user: legion_sessions
      ca_file: /etc/legion/rds-ca.pem
```

## Serve repository cache packs from Amazon S3

Use this setup once the cache can run on the cluster.
[Cache and startup probe runtime setup](#install-agent-sandbox-where-the-release-uses-it)

Create a private general-purpose S3 bucket in the EKS cluster's region.
The cache uses the `AWS_REGION` that EKS Pod Identity injects to reach the regional S3 endpoint.
Enable S3 Versioning for version-specific pack retirement.
Give a separate Kubernetes cache service account an EKS Pod Identity role that can list the bucket, read and write cache objects, and use `s3:DeleteObjectVersion` for version-specific retirement.
A release with version-specific retirement leaves packs without a version ID in place for reuse.
Grant `s3:AbortMultipartUpload` for uploads the cache can clean up itself.
Add a bucket lifecycle rule with `AbortIncompleteMultipartUpload` so S3 removes parts left by interrupted uploads after the grace period you set.
[S3 multipart upload lifecycle](https://docs.aws.amazon.com/AmazonS3/latest/userguide/mpu-abort-incomplete-mpu-lifecycle-config.html)
Give agents only the signed pack addresses that the cache returns.

```yaml
runtime:
  kubernetes:
    repository_cache:
      bucket: s3://example-legion-repository-cache
      service_account: legion-repository-cache
```

Use a fresh ordinary checkout to verify the cache.
From the workspace initialization log, check that the clone came from `source=bucket`.
