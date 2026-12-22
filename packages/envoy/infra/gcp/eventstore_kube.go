package gcp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	storagev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/storage/v1"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/eventstore"
)

const (
	// The server pod's annotations, each the SHA-256 of a file of a ConfigMap the component
	// updates in place: the server reads config.d only at its start, and the shell reads the
	// access-sync script only at its start, so a change of either rolls the pod. users.d is no
	// annotation, since the server reloads it when it changes.
	eventStoreConfigAnnotation  = "envoy-infra.sjawhar.dev/config"
	eventStoreScriptsAnnotation = "envoy-infra.sjawhar.dev/scripts"
	// eventStoreReaderConfigAnnotation, on the reader's pod template, is the SHA-256 of its
	// configuration, which Redpanda Connect reads only at its start.
	eventStoreReaderConfigAnnotation = "envoy-infra.sjawhar.dev/reader-config"
	// eventStoreReaderPasswordKey is the key of the reader's Secret holding legion_connect's
	// password.
	eventStoreReaderPasswordKey = "clickhouse-password"
	// eventStoreReaderGraceSeconds is the reader's terminationGracePeriodSeconds: its
	// configuration's shutdown_timeout, 30 s, and a margin.
	eventStoreReaderGraceSeconds = 30 + 10
)

// eventStoreServerSelector is the server pod's selector labels: what the StatefulSet selects, what
// the headless Service sends to and what the server's NetworkPolicy fences. They share no value of
// app.kubernetes.io/name or app.kubernetes.io/component with eventStoreReaderSelector, so neither
// workload adopts the other's pods.
func eventStoreServerSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "clickhouse",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "event-store",
	}
}

// eventStoreReaderSelector is the reader pod's selector labels, which the server's NetworkPolicy
// admits to the native port.
func eventStoreReaderSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "redpanda-connect",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "event-store-reader",
	}
}

// eventStoreStorageClassName is the name of the StorageClass the component declares without
// storageClassName. A StorageClass is the cluster's, not a namespace's, so the name holds the
// namespace too.
func eventStoreStorageClassName(s eventStoreSettings) string {
	return s.namespace + "-" + s.name
}

// eventStoreUsersSecret, eventStoreConfigMap, eventStoreScriptsConfigMap and eventStoreReaderName
// are the names of the server's users.d Secret, its config.d and scripts ConfigMaps, and the
// reader's Deployment, ConfigMap, Secret and NetworkPolicy.
func eventStoreUsersSecret(name string) string      { return name + "-users" }
func eventStoreConfigMap(name string) string        { return name + "-config" }
func eventStoreScriptsConfigMap(name string) string { return name + "-scripts" }
func eventStoreReaderName(name string) string       { return name + "-reader" }

// sha256Hex is the hex SHA-256 of text.
func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// eventStorePasswords are the four logins' generated passwords.
type eventStorePasswords struct {
	schema, busWriter, reader, dispatchReader pulumi.StringOutput
	backup                                    pulumi.StringOutput // with backup alone
}

// newEventStorePasswords registers the logins' passwords, 32 letters and digits each, the
// component's children on the consumer's random provider: letters and digits alone, since
// legion_connect's goes into the reader's DSN as it is. With backup it registers legion_backup's.
func newEventStorePasswords(ctx *pulumi.Context, comp *EventStore, s eventStoreSettings) (eventStorePasswords, error) {
	login := func(name string) (pulumi.StringOutput, error) {
		password, err := random.NewRandomPassword(ctx, s.name+"-"+name+"-password", &random.RandomPasswordArgs{
			Length: pulumi.Int(32), Special: pulumi.Bool(false),
		}, pulumi.Parent(comp))
		if err != nil {
			return pulumi.StringOutput{}, err
		}
		return password.Result, nil
	}
	var p eventStorePasswords
	var err error
	if p.schema, err = login("schema"); err != nil {
		return p, err
	}
	if p.busWriter, err = login("connect"); err != nil {
		return p, err
	}
	if p.reader, err = login("read"); err != nil {
		return p, err
	}
	if p.dispatchReader, err = login("dispatch"); err != nil {
		return p, err
	}
	if s.backup != nil {
		p.backup, err = login("backup")
	}
	return p, err
}

// newEventStoreKubernetes registers the store's Kubernetes children, each the component's child
// on the Kubernetes provider it builds from kubeconfig: the server (newEventStoreServer), with it
// above one replica the Keeper ensemble, the reader (newEventStoreReader), and with backup the
// backup job (newEventStoreBackupJob).
func newEventStoreKubernetes(ctx *pulumi.Context, comp *EventStore, name string, args *EventStoreArgs, s eventStoreSettings, passwords eventStorePasswords, cloud *eventStoreBackupCloud) error {
	// The provider is the component's own, so it can promise mutable ConfigMaps and Secrets:
	// pulumi-kubernetes replaces a ConfigMap or Secret whose data changes otherwise, deleting it
	// first under its fixed name, and a pod scheduled in that window fails to mount it. In place,
	// a users.xml change reaches the running server, which reloads users.d, and a change of the
	// reader's Secret moves its resourceVersion, which rolls the reader (secretChecksum).
	provider, err := kubernetes.NewProvider(ctx, s.name+"-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:             refuseDispatchSeedInSecret(args.Kubeconfig, eventStoreType+" "+name, "kubeconfig"),
		EnableServerSideApply:  pulumi.Bool(true),
		EnableConfigMapMutable: pulumi.Bool(true),
		EnableSecretMutable:    pulumi.Bool(true),
	}, pulumi.Parent(comp))
	if err != nil {
		return err
	}
	child := []pulumi.ResourceOption{pulumi.Parent(comp), pulumi.Provider(provider)}
	if err := newEventStoreServer(ctx, s, passwords, cloud, child...); err != nil {
		return err
	}
	if err := newEventStoreReader(ctx, name, args.NatsUrls, s, passwords.busWriter, child...); err != nil {
		return err
	}
	if cloud == nil {
		return nil
	}
	return newEventStoreBackupJob(ctx, s, cloud, passwords.backup, child...)
}

// newEventStoreServer registers the server, each object in the store's namespace: without
// storageClassName its StorageClass; the config.d and scripts ConfigMaps and the users.d Secret,
// with backup holding its files too; with backup, the servers' ServiceAccount <name>, acting as the
// backups' Google account; above one replica the Keeper ensemble (newEventStoreKeeper); the
// headless Service <name>; the server's NetworkPolicy; the protected StatefulSet <name>, which waits
// on all of them and on the backups' Google grants; and above one replica its PodDisruptionBudget.
func newEventStoreServer(ctx *pulumi.Context, s eventStoreSettings, passwords eventStorePasswords, cloud *eventStoreBackupCloud, opts ...pulumi.ResourceOption) error {
	// waits are what the StatefulSet waits on, and classWaits the StorageClass alone, which the
	// Keeper ensemble's claims are cut from too.
	var waits, classWaits []pulumi.Resource
	class := s.storageClassName
	if class == "" {
		class = eventStoreStorageClassName(s)
		// Retain keeps the disk when its claim is deleted, and WaitForFirstConsumer makes it in
		// the zone the pod is scheduled to.
		storageClass, err := storagev1.NewStorageClass(ctx, s.name, &storagev1.StorageClassArgs{
			Metadata:             &metav1.ObjectMetaArgs{Name: pulumi.String(class)},
			Provisioner:          pulumi.String("pd.csi.storage.gke.io"),
			Parameters:           pulumi.StringMap{"type": pulumi.String("pd-balanced")},
			ReclaimPolicy:        pulumi.String("Retain"),
			VolumeBindingMode:    pulumi.String("WaitForFirstConsumer"),
			AllowVolumeExpansion: pulumi.Bool(true),
		}, opts...)
		if err != nil {
			return err
		}
		waits, classWaits = append(waits, storageClass), []pulumi.Resource{storageClass}
	}
	configFiles := pulumi.StringMap{eventstore.ConfigFile: pulumi.String(s.configXML)}
	usersXML := pulumi.All(passwords.schema, passwords.busWriter, passwords.reader, passwords.dispatchReader).ApplyT(func(p []any) string {
		return eventstore.UsersXML(eventstore.Passwords{
			Schema: p[0].(string), BusWriter: p[1].(string), Reader: p[2].(string), DispatchReader: p[3].(string),
		})
	}).(pulumi.StringOutput)
	usersFiles := pulumi.StringMap{eventstore.UsersFile: pulumi.ToSecret(usersXML).(pulumi.StringOutput)}
	annotations := pulumi.StringMap{
		eventStoreConfigAnnotation:  pulumi.String(sha256Hex(s.configXML)),
		eventStoreScriptsAnnotation: pulumi.String(sha256Hex(s.accessSync)),
	}
	if cloud != nil {
		endpoint, backupUsers := eventStoreBackupFiles(s, cloud, passwords.backup)
		configFiles[eventstore.BackupFile] = endpoint
		usersFiles[eventstore.BackupFile] = pulumi.ToSecret(backupUsers).(pulumi.StringOutput)
		annotations[eventStoreBackupConfigAnnotation] = endpoint.ApplyT(sha256Hex).(pulumi.StringOutput)
		account, err := corev1.NewServiceAccount(ctx, s.name, &corev1.ServiceAccountArgs{
			Metadata:                     googleAccountMetaOutput(objectMeta(s.name, s.namespace), cloud.account.Email),
			AutomountServiceAccountToken: pulumi.Bool(false),
		}, opts...)
		if err != nil {
			return err
		}
		waits = append(waits, account)
		waits = append(waits, cloud.grants...)
	}
	config, err := corev1.NewConfigMap(ctx, eventStoreConfigMap(s.name), &corev1.ConfigMapArgs{
		Metadata: objectMeta(eventStoreConfigMap(s.name), s.namespace),
		Data:     configFiles,
	}, opts...)
	if err != nil {
		return err
	}
	scripts, err := corev1.NewConfigMap(ctx, eventStoreScriptsConfigMap(s.name), &corev1.ConfigMapArgs{
		Metadata: objectMeta(eventStoreScriptsConfigMap(s.name), s.namespace),
		Data:     pulumi.StringMap{eventstore.AccessSyncFile: pulumi.String(s.accessSync)},
	}, opts...)
	if err != nil {
		return err
	}
	users, err := corev1.NewSecret(ctx, eventStoreUsersSecret(s.name), &corev1.SecretArgs{
		Metadata:   objectMeta(eventStoreUsersSecret(s.name), s.namespace),
		StringData: usersFiles,
	}, opts...)
	if err != nil {
		return err
	}
	waits = append(waits, config, scripts, users)
	if s.replicas > 1 {
		keeper, err := newEventStoreKeeper(ctx, s, class, classWaits, opts...)
		if err != nil {
			return err
		}
		waits = append(waits, keeper...)
	}

	pods := eventStoreServerSelector(s.name)
	if _, err := corev1.NewService(ctx, s.name, &corev1.ServiceArgs{
		Metadata: objectMeta(s.name, s.namespace),
		Spec: &corev1.ServiceSpecArgs{
			ClusterIP: pulumi.String("None"),
			Selector:  pulumi.ToStringMap(pods),
			Ports: corev1.ServicePortArray{
				corev1.ServicePortArgs{Name: pulumi.String("http"), Port: pulumi.Int(eventstore.HTTPPort), TargetPort: pulumi.Int(eventstore.HTTPPort)},
				corev1.ServicePortArgs{Name: pulumi.String("native"), Port: pulumi.Int(eventstore.NativePort), TargetPort: pulumi.Int(eventstore.NativePort)},
			},
		},
	}, opts...); err != nil {
		return err
	}
	// The HTTP and native ports from every pod of each client namespace, and the native port from
	// the reader and, with backup, the backup job; above one replica, the interserver port, at
	// which a replica fetches parts, from the other replicas; every other port of the pod is
	// admitted to nobody.
	ingress := networkingv1.NetworkPolicyIngressRuleArray{
		ingressFrom(eventstore.HTTPPort, namespacePeers(s.clientNamespaces)),
		ingressFrom(eventstore.NativePort, namespacePeers(s.clientNamespaces)),
		ingressFrom(eventstore.NativePort, networkingv1.NetworkPolicyPeerArray{labelPeer(eventStoreReaderSelector(s.name))}),
	}
	if cloud != nil {
		ingress = append(ingress, ingressFrom(eventstore.NativePort, networkingv1.NetworkPolicyPeerArray{labelPeer(eventStoreBackupSelector(s.name))}))
	}
	if s.replicas > 1 {
		ingress = append(ingress, ingressFrom(eventstore.InterserverHTTPPort, networkingv1.NetworkPolicyPeerArray{labelPeer(pods)}))
	}
	if _, err := networkPolicy(ctx, s.name, s.namespace, pods, ingress, opts...); err != nil {
		return err
	}
	// A change to the claim template, the selector or the service name replaces a StatefulSet,
	// stopping the server; protected, such a change fails the preview instead. The claim is
	// retained when the StatefulSet is deleted or scaled down, and the disk, by a class of the
	// component's own, when the claim is deleted.
	claim := "data"
	if s.replicas > 1 {
		claim = eventStoreReplicaClaim
	}
	set, err := appsv1.NewStatefulSet(ctx, s.name, &appsv1.StatefulSetArgs{
		Metadata: objectMeta(s.name, s.namespace),
		Spec: appsv1.StatefulSetSpecArgs{
			Replicas:    pulumi.Int(s.replicas),
			ServiceName: pulumi.String(s.name),
			Selector:    &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.ToStringMap(pods), Annotations: annotations},
				Spec:     eventStoreServerPod(s, claim),
			},
			VolumeClaimTemplates: corev1.PersistentVolumeClaimTypeArray{corev1.PersistentVolumeClaimTypeArgs{
				Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String(claim)},
				Spec: &corev1.PersistentVolumeClaimSpecArgs{
					AccessModes:      pulumi.StringArray{pulumi.String("ReadWriteOnce")},
					StorageClassName: pulumi.String(class),
					Resources:        &corev1.VolumeResourceRequirementsArgs{Requests: pulumi.StringMap{"storage": gibibytes(s.diskSizeGb)}},
				},
			}},
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicyArgs{
				WhenDeleted: pulumi.String("Retain"),
				WhenScaled:  pulumi.String("Retain"),
			},
		},
	}, append(opts, pulumi.Protect(true), pulumi.DependsOn(waits))...)
	if err != nil || s.replicas == 1 {
		return err
	}
	// One server away at a time, so a drain or an upgrade leaves the others serving.
	_, err = policyv1.NewPodDisruptionBudget(ctx, s.name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(s.name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
		},
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{set}))...)
	return err
}

// eventStorePing is a probe of /ping on port, which ClickHouse's HTTP interface and Redpanda
// Connect each answer 200 while the process serves, from the kubelet, which the NetworkPolicy
// does not fence.
func eventStorePing(port, periodSeconds, failureThreshold int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		HttpGet:       &corev1.HTTPGetActionArgs{Path: pulumi.String("/ping"), Port: pulumi.Int(port)},
		PeriodSeconds: pulumi.Int(periodSeconds), TimeoutSeconds: pulumi.Int(5), FailureThreshold: pulumi.Int(failureThreshold),
	}
}

// eventStoreServerPod is the server's pod: the server, on the image's own entrypoint, with its
// data on the claim claim and its config.d and users.d mounted read-only, each a directory whole,
// so the server reads none of the image's own files there and the kubelet updates users.d in
// place; and the access-sync sidecar (eventstore.AccessSync) in the same image. Both run as the
// image's clickhouse user, whose group the pod's fsGroup gives the claim and the users.d files; the
// claim is regrouped only when its root is not that group already, since a walk of every file of a
// large store would hold each start. The startup probe gives the server ten minutes to load its
// tables before liveness counts. With backup the pod runs as the ServiceAccount <name>, whose
// Google token signs the server's writes to the backups' bucket. Above one replica the server
// names itself to the others by its pod's stable name, waits for the Keeper ensemble's quorum
// before it starts (eventstore.KeeperWaitCommand), and the replicas spread over the zones.
func eventStoreServerPod(s eventStoreSettings, claim string) corev1.PodSpecArgs {
	readOnly := func(volume, path string) corev1.VolumeMountArgs {
		return corev1.VolumeMountArgs{Name: pulumi.String(volume), MountPath: pulumi.String(path), ReadOnly: pulumi.Bool(true)}
	}
	env := corev1.EnvVarArray{
		corev1.EnvVarArgs{Name: pulumi.String(eventstore.ReplicaEnv), ValueFrom: &corev1.EnvVarSourceArgs{
			FieldRef: &corev1.ObjectFieldSelectorArgs{FieldPath: pulumi.String("metadata.name")},
		}},
		valueEnv(eventstore.SkipUserSetupEnv, "1"),
	}
	if s.replicas > 1 {
		// The pod's name under the headless Service, from the variable above it.
		env = append(env, valueEnv(eventstore.InterserverHostEnv, "$("+eventstore.ReplicaEnv+")."+s.address()))
	}
	ports := corev1.ContainerPortArray{
		corev1.ContainerPortArgs{Name: pulumi.String("http"), ContainerPort: pulumi.Int(eventstore.HTTPPort)},
		corev1.ContainerPortArgs{Name: pulumi.String("native"), ContainerPort: pulumi.Int(eventstore.NativePort)},
	}
	if s.replicas > 1 {
		ports = append(ports, corev1.ContainerPortArgs{Name: pulumi.String("interserver"), ContainerPort: pulumi.Int(eventstore.InterserverHTTPPort)})
	}
	server := corev1.ContainerArgs{
		Name:      pulumi.String("clickhouse"),
		Image:     pulumi.String(s.image),
		Env:       env,
		Ports:     ports,
		Resources: resources(s.cpu, s.memory),
		VolumeMounts: corev1.VolumeMountArray{
			corev1.VolumeMountArgs{Name: pulumi.String(claim), MountPath: pulumi.String(eventstore.DataDir)},
			readOnly("config", eventstore.ConfigDir),
			readOnly("users", eventstore.UsersDir),
		},
		StartupProbe:    eventStorePing(eventstore.HTTPPort, 10, 60),
		ReadinessProbe:  eventStorePing(eventstore.HTTPPort, 10, 3),
		LivenessProbe:   eventStorePing(eventstore.HTTPPort, 10, 6),
		SecurityContext: restrictedContainerSecurity(),
	}
	accessSync := corev1.ContainerArgs{
		Name:            pulumi.String("access-sync"),
		Image:           pulumi.String(s.image),
		Command:         pulumi.StringArray{pulumi.String("/bin/sh"), pulumi.String(eventstore.ScriptsDir + "/" + eventstore.AccessSyncFile)},
		Resources:       resources(eventStoreAccessSyncCPU, eventStoreAccessSyncMemory),
		VolumeMounts:    corev1.VolumeMountArray{readOnly("scripts", eventstore.ScriptsDir)},
		SecurityContext: restrictedContainerSecurity(),
	}
	security := restrictedPodSecurity(eventstore.ServerUID)
	security.FsGroup = pulumi.Int(eventstore.ServerUID)
	security.FsGroupChangePolicy = pulumi.String("OnRootMismatch")
	pod := corev1.PodSpecArgs{
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		SecurityContext:              security,
		Containers:                   corev1.ContainerArray{server, accessSync},
		Volumes: corev1.VolumeArray{
			corev1.VolumeArgs{Name: pulumi.String("config"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(eventStoreConfigMap(s.name))}},
			// Read by the server through the pod's group alone, as the hub listener's seed is.
			corev1.VolumeArgs{Name: pulumi.String("users"), Secret: &corev1.SecretVolumeSourceArgs{
				SecretName: pulumi.String(eventStoreUsersSecret(s.name)), DefaultMode: pulumi.Int(clusteredHubListenerSeedMode),
			}},
			corev1.VolumeArgs{Name: pulumi.String("scripts"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(eventStoreScriptsConfigMap(s.name))}},
		},
	}
	if s.backup != nil {
		pod.ServiceAccountName = pulumi.String(s.name)
	}
	if s.replicas > 1 {
		wait := eventstore.KeeperWaitCommand(s.keeperHosts)
		pod.InitContainers = corev1.ContainerArray{corev1.ContainerArgs{
			Name:            pulumi.String("keeper-wait"),
			Image:           pulumi.String(s.image),
			Command:         pulumi.ToStringArray(wait),
			Resources:       resources(eventStoreAccessSyncCPU, eventStoreAccessSyncMemory),
			SecurityContext: restrictedContainerSecurity(),
		}}
		pod.TopologySpreadConstraints = eventStoreSpread(eventStoreServerSelector(s.name), s.replicas)
	}
	return pod
}

// newEventStoreReader registers the reader, each object in the store's namespace under
// <name>-reader: its ConfigMap, holding eventstore.ReaderConfig; its Secret, holding
// legion_connect's password; the Deployment, one pod recreated on each change, since a second
// reader would bind the same durables, which waits on both; and its NetworkPolicy, which admits
// nothing, since nothing calls the reader. Its environment (eventstore.ReaderEnv) is rendered
// once natsUrls resolves, and an invalid URL fails the update naming the component and natsUrls.
func newEventStoreReader(ctx *pulumi.Context, name string, natsURLs pulumi.StringArrayInput, s eventStoreSettings, password pulumi.StringOutput, opts ...pulumi.ResourceOption) error {
	readerName := eventStoreReaderName(s.name)
	config, err := corev1.NewConfigMap(ctx, readerName, &corev1.ConfigMapArgs{
		Metadata: objectMeta(readerName, s.namespace),
		Data:     pulumi.StringMap{eventstore.ReaderConfigFile: pulumi.String(s.readerConfig)},
	}, opts...)
	if err != nil {
		return err
	}
	secret, err := corev1.NewSecret(ctx, readerName, &corev1.SecretArgs{
		Metadata:   objectMeta(readerName, s.namespace),
		StringData: pulumi.StringMap{eventStoreReaderPasswordKey: pulumi.ToSecret(password).(pulumi.StringOutput)},
	}, opts...)
	if err != nil {
		return err
	}
	env := natsURLs.ToStringArrayOutput().ApplyT(func(urls []string) ([]corev1.EnvVar, error) {
		vars, err := eventstore.ReaderEnv(urls, natsSeedPath, s.nativeAddress())
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", eventStoreType, name, err)
		}
		env := make([]corev1.EnvVar, 0, len(vars)+1)
		for _, v := range vars {
			env = append(env, corev1.EnvVar{Name: v.Name, Value: pulumi.StringRef(v.Value)})
		}
		return append(env, corev1.EnvVar{Name: eventstore.ReaderPasswordEnv, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{Name: pulumi.StringRef(readerName), Key: eventStoreReaderPasswordKey},
		}}), nil
	}).(corev1.EnvVarArrayOutput)
	pods := pulumi.ToStringMap(eventStoreReaderSelector(s.name))
	if _, err := appsv1.NewDeployment(ctx, readerName, &appsv1.DeploymentArgs{
		Metadata: objectMeta(readerName, s.namespace),
		Spec: appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(1),
			Strategy: deploymentStrategy(dispatchStrategy{strategyType: dispatchStrategyRecreate}),
			Selector: &metav1.LabelSelectorArgs{MatchLabels: pods},
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{
					Labels: pods,
					Annotations: pulumi.StringMap{
						eventStoreReaderConfigAnnotation: pulumi.String(sha256Hex(s.readerConfig)),
						"checksum/" + readerName:         secretChecksum(secret),
					},
				},
				Spec: eventStoreReaderPod(s, env),
			},
		},
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{config, secret}))...); err != nil {
		return err
	}
	_, err = networkPolicy(ctx, readerName, s.namespace, eventStoreReaderSelector(s.name), nil, opts...)
	return err
}

// eventStoreReaderPod is the reader's pod: Redpanda Connect running eventstore.ReaderConfig with
// env, its NATS seed mounted read-only from the consumer's Secret by reference, at the path the
// hub listener's takes, with the mode and fsGroup the listener's seed has for the same reason, and
// no ServiceAccount token, since it calls no Kubernetes API.
func eventStoreReaderPod(s eventStoreSettings, env corev1.EnvVarArrayInput) corev1.PodSpecArgs {
	seed := corev1.VolumeArgs{Name: pulumi.String(natsSeedFile), Secret: &corev1.SecretVolumeSourceArgs{
		SecretName:  pulumi.String(s.seedSecretName),
		DefaultMode: pulumi.Int(clusteredHubListenerSeedMode),
		Items:       corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String(s.seedSecretKey), Path: pulumi.String(natsSeedFile)}},
	}}
	reader := corev1.ContainerArgs{
		Name:  pulumi.String("reader"),
		Image: pulumi.String(s.readerImage),
		Args:  pulumi.ToStringArray(eventstore.ReaderArgs()),
		Env:   env,
		Ports: corev1.ContainerPortArray{
			corev1.ContainerPortArgs{Name: pulumi.String("http"), ContainerPort: pulumi.Int(eventstore.ReaderHTTPPort)},
		},
		Resources: resources(eventStoreReaderCPU, eventStoreReaderMemory),
		VolumeMounts: corev1.VolumeMountArray{
			corev1.VolumeMountArgs{Name: pulumi.String("config"), MountPath: pulumi.String(eventstore.ReaderConfigDir), ReadOnly: pulumi.Bool(true)},
			natsCredentialMount(seed),
		},
		LivenessProbe:   eventStorePing(eventstore.ReaderHTTPPort, 10, 6),
		ReadinessProbe:  eventStorePing(eventstore.ReaderHTTPPort, 10, 3),
		SecurityContext: restrictedContainerSecurity(),
	}
	security := restrictedPodSecurity(eventstore.ReaderUID)
	security.FsGroup = pulumi.Int(eventstore.ReaderUID)
	return corev1.PodSpecArgs{
		AutomountServiceAccountToken:  pulumi.Bool(false),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(eventStoreReaderGraceSeconds),
		SecurityContext:               security,
		Containers:                    corev1.ContainerArray{reader},
		Volumes: corev1.VolumeArray{
			corev1.VolumeArgs{Name: pulumi.String("config"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(eventStoreReaderName(s.name))}},
			seed,
		},
	}
}
