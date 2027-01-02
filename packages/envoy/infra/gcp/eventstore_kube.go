package gcp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	storagev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/storage/v1"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
)

const (
	eventStoreConfigAnnotation       = "envoy-infra.sjawhar.dev/config"
	eventStoreScriptsAnnotation      = "envoy-infra.sjawhar.dev/scripts"
	eventStoreReaderConfigAnnotation = "envoy-infra.sjawhar.dev/reader-config"
	eventStoreReaderPasswordKey      = "clickhouse-password"
	eventStoreReaderGraceSeconds     = 30 + 10
)

func eventStoreServerSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "clickhouse",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "event-store",
	}
}

func eventStoreReaderSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "redpanda-connect",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "event-store-reader",
	}
}

func eventStoreStorageClassName(s eventStoreSettings) string {
	return s.namespace + "-" + s.name
}

func eventStoreUsersSecret(name string) string      { return name + "-users" }
func eventStoreConfigMap(name string) string        { return name + "-config" }
func eventStoreScriptsConfigMap(name string) string { return name + "-scripts" }
func eventStoreReaderName(name string) string       { return name + "-reader" }
func eventStoreReaderConfigMap(name string) string  { return name + "-reader-token" }

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

type eventStorePasswords struct {
	schema, busWriter, reader, dispatchReader pulumi.StringOutput
	backup                                    pulumi.StringOutput
}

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

func newEventStoreKubernetes(ctx *pulumi.Context, comp *EventStore, name string, args *EventStoreArgs, s eventStoreSettings, passwords eventStorePasswords, cloud *eventStoreBackupCloud) error {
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

func newEventStoreServer(ctx *pulumi.Context, s eventStoreSettings, passwords eventStorePasswords, cloud *eventStoreBackupCloud, opts ...pulumi.ResourceOption) error {
	var waits, classWaits []pulumi.Resource
	class := s.storageClassName
	if class == "" {
		class = eventStoreStorageClassName(s)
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
	_, err = policyv1.NewPodDisruptionBudget(ctx, s.name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(s.name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
		},
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{set}))...)
	return err
}

func eventStorePing(port, periodSeconds, failureThreshold int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		HttpGet:       &corev1.HTTPGetActionArgs{Path: pulumi.String("/ping"), Port: pulumi.Int(port)},
		PeriodSeconds: pulumi.Int(periodSeconds), TimeoutSeconds: pulumi.Int(5), FailureThreshold: pulumi.Int(failureThreshold),
	}
}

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

func newEventStoreReader(ctx *pulumi.Context, name string, natsURLs pulumi.StringArrayInput, s eventStoreSettings, password pulumi.StringOutput, opts ...pulumi.ResourceOption) error {
	readerName := eventStoreReaderName(s.name)
	account, err := corev1.NewServiceAccount(ctx, readerName, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(readerName, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return err
	}
	configName := eventStoreReaderConfigMap(s.name)
	config, err := corev1.NewConfigMap(ctx, configName, &corev1.ConfigMapArgs{
		Metadata: objectMeta(configName, s.namespace),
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
		vars, err := eventstore.ReaderTokenEnv(urls, s.nativeAddress())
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
				Spec: eventStoreReaderPod(s, env, env.ApplyT(eventStoreReaderSignInArgs).(pulumi.StringArrayOutput)),
			},
		},
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{account, config, secret}))...); err != nil {
		return err
	}
	_, err = networkPolicy(ctx, readerName, s.namespace, eventStoreReaderSelector(s.name), nil, opts...)
	return err
}

const (
	eventStoreReaderExecutable = "/redpanda-connect"
	eventStoreReaderStartDir   = "/var/run/legion-reader"
	eventStoreReaderTokenPath  = natsCredentialDir + "/" + natsTokenFile
	eventStoreReaderStartPath  = eventStoreReaderStartDir + "/token-mtime"
)

func eventStoreReaderSignInArgs(env []corev1.EnvVar) []string {
	value := func(name string) string {
		for _, v := range env {
			if v.Name == name && v.Value != nil {
				return *v.Value
			}
		}
		return ""
	}
	return []string{"nats-sign-in", "--nats", value(eventstore.ReaderNATSURLsEnv), "--user", value(eventstore.ReaderNATSUserEnv), "--token-file", eventStoreReaderTokenPath}
}

func eventStoreReaderStartScript(executable, token, started string) string {
	password := eventstore.ReaderNATSPasswordEnv
	return "set -eu\n" +
		"token=" + core.ShellQuote(token) + " started=" + core.ShellQuote(started) + "\n" +
		`stat -L -c %Y "$token" >"$started"` + "\n" +
		password + `=$(cat "$token")` + "\n" +
		"form=\n" +
		"case $" + password + " in\n" +
		"*[!A-Za-z0-9._-]* | .* | *. | *..* | *.*.*.*) ;;\n" +
		"*.*.*) form=jwt ;;\n" +
		"esac\n" +
		`if [ "$form" != jwt ]; then` + "\n" +
		`  echo "reader: $token holds no token of a JWT's form, three nonempty parts of letters, digits, _ and - between two dots, which the auth service takes" >&2` + "\n" +
		"  exit 1\n" +
		"fi\n" +
		"export " + password + "\n" +
		"exec " + core.ShellQuote(executable) + ` "$@"` + "\n"
}

func eventStoreReaderLiveScript(token, started string, port int) string {
	return "token=" + core.ShellQuote(token) + " started=" + core.ShellQuote(started) + "\n" +
		`if [ "$(stat -L -c %Y "$token")" != "$(cat "$started")" ]; then` + "\n" +
		`  echo "the NATS token was renewed after the reader started, so the reader restarts to sign in with the new one"` + "\n" +
		"  exit 1\n" +
		"fi\n" +
		"exec wget -q -T 4 -O /dev/null http://127.0.0.1:" + strconv.Itoa(port) + "/ping\n"
}

func eventStoreReaderPod(s eventStoreSettings, env corev1.EnvVarArrayInput, signIn pulumi.StringArrayInput) corev1.PodSpecArgs {
	_, token := natsTokenCredential(s.natsAudience)
	started := corev1.VolumeArgs{Name: pulumi.String("started"), EmptyDir: &corev1.EmptyDirVolumeSourceArgs{
		Medium: pulumi.String("Memory"), SizeLimit: pulumi.String("1Mi"),
	}}
	reader := corev1.ContainerArgs{
		Name:    pulumi.String("reader"),
		Image:   pulumi.String(s.readerImage),
		Command: pulumi.ToStringArray([]string{"/bin/sh", "-c", eventStoreReaderStartScript(eventStoreReaderExecutable, eventStoreReaderTokenPath, eventStoreReaderStartPath), "reader"}),
		Args:    pulumi.ToStringArray(eventstore.ReaderArgs()),
		Env:     env,
		Ports: corev1.ContainerPortArray{
			corev1.ContainerPortArgs{Name: pulumi.String("http"), ContainerPort: pulumi.Int(eventstore.ReaderHTTPPort)},
		},
		Resources: resources(eventStoreReaderCPU, eventStoreReaderMemory),
		VolumeMounts: corev1.VolumeMountArray{
			corev1.VolumeMountArgs{Name: pulumi.String("config"), MountPath: pulumi.String(eventstore.ReaderConfigDir), ReadOnly: pulumi.Bool(true)},
			natsCredentialMount(token),
			corev1.VolumeMountArgs{Name: started.Name, MountPath: pulumi.String(eventStoreReaderStartDir)},
		},
		LivenessProbe: &corev1.ProbeArgs{
			Exec: &corev1.ExecActionArgs{Command: pulumi.ToStringArray([]string{
				"/bin/sh", "-c", eventStoreReaderLiveScript(eventStoreReaderTokenPath, eventStoreReaderStartPath, eventstore.ReaderHTTPPort),
			})},
			PeriodSeconds: pulumi.Int(10), TimeoutSeconds: pulumi.Int(5), FailureThreshold: pulumi.Int(6),
		},
		ReadinessProbe:  eventStorePing(eventstore.ReaderHTTPPort, 10, 3),
		SecurityContext: restrictedContainerSecurity(),
	}
	check := corev1.ContainerArgs{
		Name:            pulumi.String("nats-sign-in"),
		Image:           pulumi.String(s.envoyImage),
		Command:         pulumi.StringArray{pulumi.String(core.EnvoyInfraExecutable)},
		Args:            signIn,
		Resources:       resources(eventStoreReaderCPU, eventStoreReaderMemory),
		VolumeMounts:    corev1.VolumeMountArray{natsCredentialMount(token)},
		SecurityContext: restrictedContainerSecurity(),
	}
	return corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(eventStoreReaderName(s.name)),
		AutomountServiceAccountToken:  pulumi.Bool(false),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(eventStoreReaderGraceSeconds),
		SecurityContext:               restrictedPodSecurity(eventstore.ReaderUID),
		InitContainers:                corev1.ContainerArray{check},
		Containers:                    corev1.ContainerArray{reader},
		Volumes: corev1.VolumeArray{
			corev1.VolumeArgs{Name: pulumi.String("config"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(eventStoreReaderConfigMap(s.name))}},
			token,
			started,
		},
	}
}
