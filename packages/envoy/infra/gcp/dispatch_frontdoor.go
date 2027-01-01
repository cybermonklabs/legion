package gcp

import (
	"fmt"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	rbacv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/rbac/v1"
	"github.com/pulumi/pulumi-tailscale/sdk/go/tailscale"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

const (
	dispatchFrontDoorStateMount        = "/var/lib/frontdoor"
	dispatchFrontDoorTLSMount          = "/etc/frontdoor-tls"
	dispatchServiceAccountTokenDir     = "/var/run/secrets/kubernetes.io/serviceaccount"
	dispatchServiceAccountTokenSeconds = 3607
	dispatchServeMount                 = "/etc/tailscale"
	dispatchServeConfig                = dispatchServeMount + "/serve.json"

	dispatchFrontDoorUID = 999

	dispatchFrontDoorGraceSeconds = 60

	dispatchCertificateClaimsAnnotation = "legion.dev/certificate-claims"
	dispatchCertificateClaimsPerWeek    = 3
	dispatchCertificateClaimWindow      = 7 * 24 * 60 * 60
	dispatchCertNotDueSeconds           = 21 * 24 * 60 * 60
	dispatchFrontDoorNodesAnnotation    = "legion.dev/front-door-nodes"
	dispatchFrontDoorNodesKeepSeconds   = 30 * 24 * 60 * 60
)

type dispatchCertPaths struct {
	service   tailnetServicePaths
	secret    string
	tokens    string
	secretURL string
}

func (p dispatchCertPaths) cache() string { return p.service.stateDir() + "/certs" }

func dispatchFrontDoorPaths(namespace, tlsSecret string) dispatchCertPaths {
	return dispatchCertPaths{
		service:   tailnetServicePaths{mount: dispatchFrontDoorStateMount},
		secret:    dispatchFrontDoorTLSMount,
		tokens:    dispatchServiceAccountTokenDir,
		secretURL: fmt.Sprintf("https://kubernetes.default.svc/api/v1/namespaces/%s/secrets/%s", namespace, tlsSecret),
	}
}

func dispatchScriptVars(vars [][2]string) string {
	var b strings.Builder
	for _, v := range vars {
		fmt.Fprintf(&b, "%s=%s\n", v[0], core.ShellQuote(v[1]))
	}
	return b.String()
}

func dispatchCertSeedScript(p dispatchCertPaths, fqdn string) string {
	return dispatchScriptVars([][2]string{{"cache", p.cache()}, {"secret", p.secret}, {"fqdn", fqdn}}) + "set -eu\n" + dispatchCertCopyFuncs + dispatchCertSeedBody
}

const dispatchCertSeedBody = `mkdir -p "$cache"
chmod 0700 "$cache"
if [ -s "$secret/tls.crt" ] && [ -s "$secret/tls.key" ] && [ -s "$secret/acme-account.key.pem" ]; then
  copycert
  cp "$secret/acme-account.key.pem" "$cache/acme-account.key.pem"
  chmod 0600 "$cache/acme-account.key.pem"
  echo "seeded the cached certificate for $fqdn from $secret"
else
  echo "no published certificate in $secret; the claim gate decides whether this pod orders one"
fi
`

const dispatchCertCopyFuncs = `copycert() {
  cp "$secret/tls.crt" "$cache/$fqdn.crt.tmp" && cp "$secret/tls.key" "$cache/$fqdn.key.tmp" &&
    chmod 0644 "$cache/$fqdn.crt.tmp" && chmod 0600 "$cache/$fqdn.key.tmp" &&
    mv "$cache/$fqdn.key.tmp" "$cache/$fqdn.key" && mv "$cache/$fqdn.crt.tmp" "$cache/$fqdn.crt"
}
`

func dispatchCertPublishScript(p dispatchCertPaths, fqdn string) string {
	return dispatchScriptVars([][2]string{
		{"state", p.service.stateDir()}, {"cache", p.cache()}, {"secret", p.secret}, {"fqdn", fqdn}, {"tokens", p.tokens}, {"url", p.secretURL},
		{"flag_file", p.service.advertiseFlag()}, {"node_file", p.service.nodeID()},
		{"claims_max", strconv.Itoa(dispatchCertificateClaimsPerWeek)}, {"window", strconv.Itoa(dispatchCertificateClaimWindow)},
		{"not_due", strconv.Itoa(dispatchCertNotDueSeconds)}, {"keep", strconv.Itoa(dispatchFrontDoorNodesKeepSeconds)},
		{"claims_key", dispatchCertificateClaimsAnnotation}, {"nodes_key", dispatchFrontDoorNodesAnnotation},
	}) + "set -u\n" + dispatchCertCopyFuncs + dispatchCertFuncs + dispatchCertClaimBody + dispatchCertPublishBody + dispatchCertPublishLoop
}

const dispatchCertFuncs = `kube() {
  curl -sS -f --cacert "$tokens/ca.crt" -H @/dev/fd/3 "$@" 3<<EOF
Authorization: Bearer $(cat "$tokens/token")
EOF
}
# notafter prints a PEM certificate's notAfter as seconds since the epoch, and fails, printing
# nothing, unless its subjectAltName names $fqdn exactly.
notafter() {
  openssl x509 -noout -ext subjectAltName -in "$1" 2>/dev/null |
    tr ',' '\n' | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' | grep -Fqx "DNS:$fqdn" || return 1
  enddate=$(openssl x509 -noout -enddate -in "$1" 2>/dev/null) || return 1
  date -u -d "${enddate#notAfter=}" +%s 2>/dev/null
}
`

const dispatchCertPublishLoop = `trap 'exit 0' TERM
( while :; do gate; sleep 30 & wait "$!"; done ) &
gate_pid=$!
while true; do
  if ! kill -0 "$gate_pid" 2>/dev/null; then
    echo "the claim gate (pid $gate_pid) has exited, and only it lets this pod advertise the Service: exiting so the container restarts it" >&2
    exit 1
  fi
  publish
  sleep 60 & wait "$!"
done
`

const dispatchCertPublishBody = `crt=$cache/$fqdn.crt
key=$cache/$fqdn.key
account=$cache/acme-account.key.pem
waiting=
# unreadable ends the container, naming what it cannot read.
unreadable() {
  echo "$1 is not readable by uid $(id -u): this container's identity cannot read tailscaled's certificate cache, so the Secret will never be written" >&2
  exit 1
}
publish() {
  for dir in "$state" "$cache"; do
    if [ -e "$dir" ] && ! { [ -r "$dir" ] && [ -x "$dir" ]; }; then unreadable "$dir"; fi
  done
  for file in "$crt" "$key" "$account"; do
    if [ -e "$file" ] && [ ! -r "$file" ]; then unreadable "$file"; fi
  done
  if ! { [ -s "$crt" ] && [ -s "$key" ] && [ -s "$account" ]; }; then
    if [ -z "$waiting" ]; then
      echo "waiting for tailscaled to cache a certificate under $cache"
      waiting=1
    fi
    return 0
  fi
  mine=$(notafter "$crt")
  [ -n "$mine" ] || return 0
  theirs=
  if [ -s "$secret/tls.crt" ]; then theirs=$(notafter "$secret/tls.crt"); fi
  if [ -n "$theirs" ] && [ "$mine" -le "$theirs" ]; then return 0; fi
  body=$(printf '{"data":{"tls.crt":"%s","tls.key":"%s","acme-account.key.pem":"%s"}}' \
    "$(base64 <"$crt" | tr -d '\n')" "$(base64 <"$key" | tr -d '\n')" "$(base64 <"$account" | tr -d '\n')")
  # The body holds the private keys, so it reaches curl on standard input from printf, a shell
  # builtin, and is in no command line.
  if printf '%s' "$body" | kube -X PATCH "$url" -H 'Content-Type: application/merge-patch+json' --data-binary @- >/dev/null; then
    echo "published a later certificate for $fqdn"
  else
    echo "publishing the certificate for $fqdn failed; retrying in 60s" >&2
  fi
}
`

const dispatchCertClaimBody = `at() { date -u +%Y-%m-%dT%H:%M:%SZ; }
log() { echo "$(at) $1 $2 | $3 | $4"; }
# left prints the seconds until a PEM certificate's notAfter, and fails unless its
# subjectAltName names $fqdn exactly.
left() {
  end=$(notafter "$1") || return 1
  echo $((end - $(date -u +%s)))
}
# annotation prints the value of the Secret's annotation $1 as the pass read it, or nothing. The
# key's dots are escaped, so only the key itself, quoted, matches.
annotation() {
  k=$(printf '%s' "$1" | sed 's/\./\\./g')
  printf '%s' "$body" | sed -n "s|.*\"$k\": *\"\([^\"]*\)\".*|\1|p"
}
# entry succeeds when $1 is a ledger entry this gate writes: an epoch of 1 to 12 digits with no
# leading zero (the shell reads a leading zero as octal and fails on 8 or 9, and a longer number
# overflows its arithmetic, either of which would end this loop), then "/" and characters a pod
# name or node id holds. Anything else, a hand edit or a value an escaped quote cut short, is
# skipped and so dropped at the next write, rather than carried into the merge patch's JSON.
entry() {
  t=${1%%/*}
  case "$t" in ''|0*|*[!0-9]*|?????????????*) return 1 ;; esac
  case "${1#*/}" in ''|*[!A-Za-z0-9./-]*) return 1 ;; esac
  case "$1" in */*) return 0 ;; esac
  return 1
}
# patch writes the annotations $1 (JSON members) on the Secret, with the resourceVersion the pass
# read as the precondition, so a write after another pod's fails with 409 and writes nothing.
patch() {
  kube -X PATCH "$url" -H 'Content-Type: application/merge-patch+json' \
    --data-binary "{\"metadata\":{\"resourceVersion\":\"$rv\",\"annotations\":{$1}}}" >/dev/null 2>&1
}
gate() {
  me=${HOSTNAME:-$(hostname)}
  if [ ! -s "$node_file" ]; then
    log happened "certificate budget" "cat $node_file" "this pod's node id is not read yet: not advertising; again in 30s"
    return 1
  fi
  id=$(cat "$node_file")
  # A StableNodeID is alphanumeric; anything else would be written into the merge patch below
  # unescaped, so it is not recorded at all.
  case "$id" in ''|*[!A-Za-z0-9]*)
    log happened "certificate budget" "cat $node_file" "the node id is not alphanumeric: not recording it, not advertising; again in 30s"
    return 1 ;;
  esac
  cached=$cache/$fqdn.crt
  why=
  # A flag holds the node id it was set for, then why. A pod advertising already takes no claim
  # and copies nothing: the registry is read, and this pod's entry under its current node id
  # written again when it is missing.
  flagged=
  if [ -e "$flag_file" ]; then
    read -r flagged prev <"$flag_file" || :
    why=${prev:-flag set}
  elif l=$(left "$cached") && [ "$l" -gt "$not_due" ]; then
    why="cached certificate, ${l}s left"
    log happened "certificate budget" "openssl x509 -enddate -in $cached" "the cache holds the certificate with ${l}s left: advertise, no claim"
  elif l=$(left "$secret/tls.crt") && [ "$l" -gt "$not_due" ] && [ -s "$secret/tls.key" ]; then
    copycert || return 1
    if [ ! -s "$cache/acme-account.key.pem" ] && [ -s "$secret/acme-account.key.pem" ]; then
      cp "$secret/acme-account.key.pem" "$cache/acme-account.key.pem" && chmod 0600 "$cache/acme-account.key.pem"
    fi
    why="published certificate, ${l}s left"
    log happened "certificate budget" "openssl x509 -enddate -in $secret/tls.crt" "the Secret holds the certificate with ${l}s left: copied into the cache, advertise, no claim"
  fi
  if ! body=$(kube -H 'Accept: application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1' "$url" 2>/dev/null); then
    log happened "certificate budget" "GET $url" "the claim ledger could not be read: not advertising; again in 30s"
    return 1
  fi
  body=$(printf '%s' "$body" | tr -d '\n')
  rv=$(printf '%s' "$body" | sed -n 's/.*"resourceVersion": *"\([0-9]*\)".*/\1/p')
  claims=$(annotation "$claims_key")
  nodes=$(annotation "$nodes_key")
  now=$(date -u +%s)
  if [ -z "$rv" ]; then
    log happened "certificate budget" "GET $url" "no resourceVersion read: not advertising; again in 30s"
    return 1
  fi
  # The registry carried forward: every entry younger than the keep window but this pod's entry
  # for its current node id, then that one, fresh. This pod's entries for older node ids stay, so
  # a node it was before a re-registration is still named as the front door's.
  reg=
  for e in $nodes; do
    entry "$e" || continue
    t=${e%%/*}
    rest=${e#*/}
    [ $((now - t)) -lt "$keep" ] || continue
    [ "$rest" = "$me/$id" ] && continue
    reg="$reg $e"
  done
  reg="${reg# } $now/$me/$id"
  reg=${reg# }
  live=
  count=0
  mine=
  for c in $claims; do
    entry "$c" || continue
    t=${c%%/*}
    [ $((now - t)) -lt "$window" ] || continue
    live="$live $c"
    count=$((count + 1))
    [ "${c#*/}" = "$me" ] && mine=$c
  done
  live=${live# }
  newclaims=$live
  if [ -e "$flag_file" ]; then
    case " $nodes " in *"/$me/$id "*) return 0 ;; esac
    log happened "certificate budget" "GET $url" "this pod advertises (its flag names node ${flagged:-none}), and the registry lacks $me/$id: recording it again"
  fi
  if [ -z "$why" ]; then
    log happened "certificate budget" "GET $url" "claims in the last ${window}s: $count of $claims_max:${live:- none}"
    if [ -n "$mine" ]; then
      why="claim $mine"
      log happened "certificate budget" "GET $url" "this pod holds claim $mine: advertise"
    elif [ "$count" -ge "$claims_max" ]; then
      log happened "certificate budget" "GET $url" "no claim left: not advertising, so this pod orders no certificate for $fqdn; again in 30s"
      return 1
    else
      newclaims="${live:+$live }$now/$me"
      why="claim $now/$me"
    fi
  fi
  log asked "certificate budget" "PATCH $url (resourceVersion $rv)" "$why; node $me=$id"
  if patch "\"$claims_key\":\"$newclaims\",\"$nodes_key\":\"$reg\""; then
    echo "$id $why" >"$flag_file"
    case "$why" in
      "claim $now/$me") log happened "certificate budget" "PATCH $url" "claim $now/$me taken, node $id recorded: advertise" ;;
      *) log happened "certificate budget" "PATCH $url" "node $id recorded: advertise ($why)" ;;
    esac
    return 0
  fi
  log happened "certificate budget" "PATCH $url" "the write was refused (another pod's write, or the API): again in 30s"
  return 1
}
`

func newDispatchTailscaleService(ctx *pulumi.Context, comp *Dispatch, s dispatchSettings, waitFor []pulumi.Resource) (*tailscale.Service, error) {
	return tailscale.NewService(ctx, s.hostname, &tailscale.ServiceArgs{
		Name:    pulumi.String(tailnetServiceName(s.hostname)),
		Comment: pulumi.String("Dispatch, served at " + core.TailnetHostName(s.hostname, s.tailnetDNSName)),
		Ports:   pulumi.StringArray{pulumi.String("tcp:443")},
	}, pulumi.Parent(comp), pulumi.Protect(s.deletionProtection), pulumi.DependsOn(waitFor))
}

func newDispatchFrontDoor(ctx *pulumi.Context, s dispatchSettings, service *tailscale.Service, waitFor []pulumi.Resource, identity *TailnetIdentityArgs, metadata func(string) *metav1.ObjectMetaArgs, child []pulumi.ResourceOption) (corev1.PodSpecArgs, []pulumi.ResourceOption, error) {
	name := s.hostname + "-tailnet"
	tlsName := name + "-tls"
	serveName := s.hostname + "-serve"
	fqdn := core.TailnetHostName(s.hostname, s.tailnetDNSName)
	paths := dispatchFrontDoorPaths(s.namespace, tlsName)

	account, err := corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{Metadata: tailnetIdentityAccountMeta(metadata(name), identity)}, child...)
	if err != nil {
		return corev1.PodSpecArgs{}, nil, err
	}
	tlsSecret, err := corev1.NewSecret(ctx, tlsName, &corev1.SecretArgs{Metadata: metadata(tlsName)},
		append(append([]pulumi.ResourceOption{}, child...), pulumi.IgnoreChanges([]string{"data", "stringData"}))...)
	if err != nil {
		return corev1.PodSpecArgs{}, nil, err
	}
	role, err := rbacv1.NewRole(ctx, tlsName, &rbacv1.RoleArgs{
		Metadata: metadata(tlsName),
		Rules: rbacv1.PolicyRuleArray{rbacv1.PolicyRuleArgs{
			ApiGroups: pulumi.StringArray{pulumi.String("")}, Resources: pulumi.StringArray{pulumi.String("secrets")},
			ResourceNames: pulumi.StringArray{pulumi.String(tlsName)},
			Verbs:         pulumi.StringArray{pulumi.String("get"), pulumi.String("patch")},
		}},
	}, child...)
	if err != nil {
		return corev1.PodSpecArgs{}, nil, err
	}
	roleName := pulumi.All(role.ID(), role.Metadata.Name().Elem()).ApplyT(func(v []any) string { return v[1].(string) }).(pulumi.StringOutput)
	if _, err := rbacv1.NewRoleBinding(ctx, tlsName, &rbacv1.RoleBindingArgs{
		Metadata: metadata(tlsName),
		RoleRef:  rbacv1.RoleRefArgs{ApiGroup: pulumi.String("rbac.authorization.k8s.io"), Kind: pulumi.String("Role"), Name: roleName},
		Subjects: rbacv1.SubjectArray{rbacv1.SubjectArgs{Kind: pulumi.String("ServiceAccount"), Name: pulumi.String(name), Namespace: pulumi.String(s.namespace)}},
	}, child...); err != nil {
		return corev1.PodSpecArgs{}, nil, err
	}

	socks5Server := ""
	if !s.natsInCluster {
		socks5Server = "0.0.0.0:" + strconv.Itoa(dispatchSOCKS5Port)
	}
	host := tailnetServiceHost{
		paths: paths.service, name: s.hostname, identity: identity,
		tags: s.tags, serveConfig: dispatchServeConfig,
		socks5Server: socks5Server,
		graceSeconds: dispatchFrontDoorGraceSeconds,
		certificate:  fqdn,
	}
	if identity == nil {
		host.authKeySecret, host.authKeyKey = s.hostname+tailnetAuthKeySuffix, "TS_AUTHKEY"
	}

	serve, err := corev1.NewConfigMap(ctx, serveName, &corev1.ConfigMapArgs{
		Metadata: metadata(serveName),
		Data:     pulumi.StringMap{"serve.json": pulumi.String(tailnetServeHTTPS(s.hostname, s.tailnetDNSName, s.clusterURL()))},
	}, append(append([]pulumi.ResourceOption{}, child...), pulumi.DependsOn([]pulumi.Resource{service}))...)
	if err != nil {
		return corev1.PodSpecArgs{}, nil, err
	}

	shell := func(script string) (pulumi.StringArray, pulumi.StringArray) {
		return pulumi.StringArray{pulumi.String("/bin/sh"), pulumi.String("-c")}, pulumi.StringArray{pulumi.String(script)}
	}
	stateMount := corev1.VolumeMountArgs{Name: pulumi.String("state"), MountPath: pulumi.String(dispatchFrontDoorStateMount)}
	tlsMount := corev1.VolumeMountArgs{Name: pulumi.String("tls"), MountPath: pulumi.String(dispatchFrontDoorTLSMount), ReadOnly: pulumi.Bool(true)}
	seedCommand, seedArgs := shell(dispatchCertSeedScript(paths, fqdn))
	publishCommand, publishArgs := shell(dispatchCertPublishScript(paths, fqdn))
	advertiserCommand, advertiserArgs := shell(tailnetAdvertiserScript(host))
	pod := corev1.PodSpecArgs{
		ServiceAccountName: pulumi.String(name), AutomountServiceAccountToken: pulumi.Bool(false), EnableServiceLinks: pulumi.Bool(false),
		SecurityContext:               restrictedPodSecurity(dispatchFrontDoorUID),
		TerminationGracePeriodSeconds: pulumi.Int(dispatchFrontDoorGraceSeconds),
		InitContainers: corev1.ContainerArray{
			corev1.ContainerArgs{
				Name: pulumi.String("cert-seed"), Image: pulumi.String(s.images.tailscale), Command: seedCommand, Args: seedArgs,
				VolumeMounts: corev1.VolumeMountArray{stateMount, tlsMount},
				Resources:    resources("100m", "128Mi"), SecurityContext: restrictedContainerSecurity(),
			},
		},
		Containers: corev1.ContainerArray{
			corev1.ContainerArgs{
				Name: pulumi.String("tailscale"), Image: pulumi.String(s.images.tailscale), Env: tailnetServiceEnv(host),
				VolumeMounts: corev1.VolumeMountArray{
					corev1.VolumeMountArgs{Name: pulumi.String("serve"), MountPath: pulumi.String(dispatchServeMount)},
					stateMount,
				},
				StartupProbe: tailnetServiceStartup(host), ReadinessProbe: tailnetServiceReadiness(host), LivenessProbe: tailnetServiceLiveness(host),
				Lifecycle: tailnetPreStop(host),
				Resources: resources("500m", "512Mi"), SecurityContext: restrictedContainerSecurity(),
			},
			corev1.ContainerArgs{
				Name: pulumi.String("cert-publish"), Image: pulumi.String(s.images.tools), Command: publishCommand, Args: publishArgs,
				Env: corev1.EnvVarArray{corev1.EnvVarArgs{Name: pulumi.String("HOSTNAME"), ValueFrom: &corev1.EnvVarSourceArgs{
					FieldRef: &corev1.ObjectFieldSelectorArgs{FieldPath: pulumi.String("metadata.name")},
				}}},
				VolumeMounts: corev1.VolumeMountArray{stateMount, tlsMount,
					corev1.VolumeMountArgs{Name: pulumi.String("token"), MountPath: pulumi.String(dispatchServiceAccountTokenDir), ReadOnly: pulumi.Bool(true)},
				},
				Resources: resources("100m", "128Mi"), SecurityContext: restrictedContainerSecurity(),
			},
			corev1.ContainerArgs{
				Name: pulumi.String("advertiser"), Image: pulumi.String(s.images.tailscale), Command: advertiserCommand, Args: advertiserArgs,
				VolumeMounts: corev1.VolumeMountArray{stateMount},
				Resources:    resources("100m", "128Mi"), SecurityContext: restrictedContainerSecurity(),
			},
		},
		Volumes: corev1.VolumeArray{
			corev1.VolumeArgs{Name: pulumi.String("state"), EmptyDir: &corev1.EmptyDirVolumeSourceArgs{}},
			corev1.VolumeArgs{Name: pulumi.String("serve"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(serveName)}},
			corev1.VolumeArgs{Name: pulumi.String("tls"), Secret: &corev1.SecretVolumeSourceArgs{SecretName: pulumi.String(tlsName), Optional: pulumi.Bool(false)}},
			corev1.VolumeArgs{Name: pulumi.String("token"), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
				corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{
					Path: pulumi.String("token"), ExpirationSeconds: pulumi.Int(dispatchServiceAccountTokenSeconds),
				}},
				corev1.VolumeProjectionArgs{ConfigMap: &corev1.ConfigMapProjectionArgs{
					Name: pulumi.String("kube-root-ca.crt"), Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String("ca.crt"), Path: pulumi.String("ca.crt")}},
				}},
				corev1.VolumeProjectionArgs{DownwardAPI: &corev1.DownwardAPIProjectionArgs{Items: corev1.DownwardAPIVolumeFileArray{corev1.DownwardAPIVolumeFileArgs{
					Path: pulumi.String("namespace"), FieldRef: &corev1.ObjectFieldSelectorArgs{ApiVersion: pulumi.String("v1"), FieldPath: pulumi.String("metadata.namespace")},
				}}}},
			}}},
		},
	}
	deps := []pulumi.Resource{serve, tlsSecret, service}
	if identity != nil {
		deps = append(deps, account)
	}
	opts := []pulumi.ResourceOption{pulumi.DependsOn(append(deps, waitFor...))}
	return pod, opts, nil
}
