package gcp

import (
	"fmt"
	"slices"
	"strings"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type googleBrokerTLSResources struct {
	container *corev1.ContainerArgs
	volumes   corev1.VolumeArray
	waits     []pulumi.Resource
}

func googleBrokerTLSConfig(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, ns []pulumi.Resource) (googleBrokerTLSResources, error) {
	var result googleBrokerTLSResources
	if s.CertificateIssuer != "" {
		meta := objectMeta(s.physical("certificate"), s.Namespace)
		meta.Annotations = pulumi.StringMap{"pulumi.com/waitFor": pulumi.String("condition=Ready")}
		spec := pulumi.Map{
			"secretName": pulumi.String(s.TLSSecretName), "dnsNames": pulumi.ToStringArray([]string{s.Hostname}),
			"issuerRef": pulumi.StringMap{"name": pulumi.String(s.CertificateIssuer), "kind": pulumi.String(s.CertificateIssuerKind)},
		}
		if s.CertificatePrivateKeyRotationPolicy != "" {
			spec["privateKey"] = pulumi.StringMap{"rotationPolicy": pulumi.String(s.CertificatePrivateKeyRotationPolicy)}
		}
		if count := s.CertificateRevisionHistoryLimit; count != nil {
			spec["revisionHistoryLimit"] = pulumi.Int(*count)
		}
		cert, err := apiextensions.NewCustomResource(ctx, s.logical("certificate"), &apiextensions.CustomResourceArgs{
			ApiVersion: pulumi.String("cert-manager.io/v1"), Kind: pulumi.String("Certificate"), Metadata: meta,
			OtherFields: kubernetes.UntypedArgs{"spec": spec},
		}, s.options(comp, "certificate", pulumi.DependsOn(ns), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))...)
		if err != nil {
			return result, err
		}
		result.waits = append(result.waits, cert)
	}
	if s.PodTLSImage == "" {
		return result, nil
	}
	configName := s.physical("tlsConfig")
	config, err := corev1.NewConfigMap(ctx, s.logical("tlsConfig"), &corev1.ConfigMapArgs{
		Metadata: objectMeta(configName, s.Namespace),
		Data:     pulumi.StringMap{"nginx.conf": pulumi.String(googleBrokerNginxConfig(s))},
	}, s.options(comp, "tlsConfig", pulumi.DependsOn(ns))...)
	if err != nil {
		return result, err
	}
	result.waits = append(result.waits, config)
	result.volumes = corev1.VolumeArray{
		googleBrokerSecretVolume("tls", s.TLSSecretName),
		&corev1.VolumeArgs{Name: pulumi.String("tls-config"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(configName)}},
	}
	ports := corev1.ContainerPortArray{&corev1.ContainerPortArgs{Name: pulumi.String("https"), ContainerPort: pulumi.Int(googleBrokerTLS)}}
	if s.TrustedProxy != nil {
		ports = append(ports, &corev1.ContainerPortArgs{Name: pulumi.String("https-proxied"), ContainerPort: pulumi.Int(googleBrokerTrustedTLS)})
	}
	if s.Airlock != nil && len(s.PodTLSProxyProtocolCIDRs) != 0 {
		ports = append(ports, &corev1.ContainerPortArgs{Name: pulumi.String("airlock"), ContainerPort: pulumi.Int(googleBrokerProxy)})
	}
	if s.Edge != nil {
		ports = append(ports, &corev1.ContainerPortArgs{Name: pulumi.String("edge"), ContainerPort: pulumi.Int(googleBrokerEdgeTLS)})
	}
	result.container = &corev1.ContainerArgs{
		Name: pulumi.String("tls-terminator"), Image: pulumi.String(s.PodTLSImage), RestartPolicy: pulumi.String("Always"),
		Command: pulumi.ToStringArray([]string{"/bin/sh", "-c", googleBrokerTLSRun}),
		Ports:   ports,
		StartupProbe: &corev1.ProbeArgs{
			TcpSocket: &corev1.TCPSocketActionArgs{Port: pulumi.Int(googleBrokerTLS)}, PeriodSeconds: pulumi.Int(5), FailureThreshold: pulumi.Int(60),
		},
		SecurityContext: googleBrokerContainerSecurity(101), Resources: googleBrokerResources("250m", "256Mi"),
		VolumeMounts: corev1.VolumeMountArray{
			&corev1.VolumeMountArgs{Name: pulumi.String("tls"), MountPath: pulumi.String("/certs"), ReadOnly: pulumi.Bool(true)},
			&corev1.VolumeMountArgs{Name: pulumi.String("tls-config"), MountPath: pulumi.String("/etc/broker-tls"), ReadOnly: pulumi.Bool(true)},
		},
	}
	return result, nil
}

const googleBrokerNginx = `worker_processes 1;
pid /tmp/broker-nginx.pid;
error_log stderr warn;
events { worker_connections 1024; }
http {
    access_log off;
    client_body_temp_path /tmp/broker-client;
    proxy_temp_path /tmp/broker-proxy;
    fastcgi_temp_path /tmp/broker-fastcgi;
    uwsgi_temp_path /tmp/broker-uwsgi;
    scgi_temp_path /tmp/broker-scgi;
`

const googleBrokerNginxHTTPS = `    server {
        listen %d ssl%s;
        ssl_certificate /certs/tls.crt;
        ssl_certificate_key /certs/tls.key;
        ssl_protocols TLSv1.2 TLSv1.3;
%s        location / {
            proxy_pass http://127.0.0.1:%d;
            proxy_http_version 1.1;
            proxy_set_header Host $host;
            proxy_set_header X-Forwarded-Proto https;
%s        }
    }
`

func googleBrokerNginxConfig(s googleBrokerSettings) string {
	var config, trusted, edgeAccess strings.Builder
	protocol := ""
	if len(s.PodTLSProxyProtocolCIDRs) != 0 {
		protocol = " proxy_protocol"
		for _, cidr := range s.PodTLSProxyProtocolCIDRs {
			fmt.Fprintf(&trusted, "        set_real_ip_from %s;\n", cidr)
		}
		trusted.WriteString("        real_ip_header proxy_protocol;\n")
	}
	config.WriteString(googleBrokerNginx)
	fmt.Fprintf(&config, googleBrokerNginxHTTPS, googleBrokerTLS, protocol, trusted.String(), googleBrokerAPI,
		"            proxy_set_header X-Forwarded-For $remote_addr;\n")
	if s.TrustedProxy != nil {
		fmt.Fprintf(&config, googleBrokerNginxHTTPS, googleBrokerTrustedTLS, "", "", googleBrokerAPI, "")
	}
	if s.Edge != nil {
		for _, cidr := range s.Edge.IngressCIDRs {
			fmt.Fprintf(&edgeAccess, "        allow %s;\n", cidr)
		}
		edgeAccess.WriteString("        deny all;\n")
		fmt.Fprintf(&config, googleBrokerNginxHTTPS, googleBrokerEdgeTLS, "", edgeAccess.String(), googleBrokerEdge, "")
	}
	config.WriteString("}\n")
	if s.Airlock != nil && protocol != "" {
		fmt.Fprintf(&config, `stream {
    server {
        listen %d proxy_protocol;
`, googleBrokerProxy)
		for _, cidr := range s.PodTLSProxyProtocolCIDRs {
			fmt.Fprintf(&config, "        allow %s;\n", cidr)
		}
		fmt.Fprintf(&config, `        deny all;
        proxy_pass 127.0.0.1:%d;
        proxy_timeout 3600s;
    }
}
`, googleBrokerProxyLocal)
	}
	return config.String()
}

const googleBrokerTLSRun = `set -eu
cfg=/etc/broker-tls/nginx.conf
last=$(cksum "$cfg" /certs/tls.crt /certs/tls.key)
nginx -c "$cfg" -g 'daemon off;' &
server=$!
trap 'kill -QUIT "$server" 2>/dev/null || :; wait "$server"; exit' TERM INT
while kill -0 "$server" 2>/dev/null; do
    sleep 10 &
    wait "$!"
    current=$(cksum "$cfg" /certs/tls.crt /certs/tls.key) || continue
    if [ "$current" != "$last" ] && nginx -t -c "$cfg" && nginx -s reload -c "$cfg"; then
        last=$current
    fi
done
wait "$server"
`

func googleBrokerEntrance(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, labels map[string]string, app pulumi.Resource, tls []pulumi.Resource) (pulumi.Resource, error) {
	if s.ExistingService {
		return app, nil
	}
	port, target, portName := 80, googleBrokerAPI, "http"
	if s.PodTLSImage != "" {
		port, target, portName = 443, googleBrokerTLS, "https"
	}
	ports := corev1.ServicePortArray{&corev1.ServicePortArgs{
		Name: pulumi.String(portName), Port: pulumi.Int(port), TargetPort: pulumi.Int(target),
	}}
	if s.TrustedProxy != nil {
		ports = append(ports, &corev1.ServicePortArgs{
			Name: pulumi.String("https-proxied"), Port: pulumi.Int(googleBrokerTrustedTLS), TargetPort: pulumi.Int(googleBrokerTrustedTLS),
		})
	}
	if s.Airlock != nil {
		ports = append(ports, &corev1.ServicePortArgs{Name: pulumi.String("airlock"), Port: pulumi.Int(googleBrokerProxy), TargetPort: pulumi.Int(googleBrokerProxy)})
	}
	if s.Edge != nil {
		ports = append(ports, &corev1.ServicePortArgs{Name: pulumi.String("edge"), Port: pulumi.Int(googleBrokerEdgeTLS), TargetPort: pulumi.Int(googleBrokerEdgeTLS)})
	}
	serviceName := s.physical("service")
	service, err := corev1.NewService(ctx, s.logical("service"), &corev1.ServiceArgs{
		Metadata: objectMeta(serviceName, s.Namespace),
		Spec:     &corev1.ServiceSpecArgs{Selector: pulumi.ToStringMap(labels), Ports: ports},
	}, s.options(comp, "service", pulumi.DependsOn([]pulumi.Resource{app}))...)
	if err != nil || s.IngressClassName == "" {
		return service, err
	}
	meta := objectMeta(s.physical("ingress"), s.Namespace)
	meta.Annotations = pulumi.ToStringMap(s.IngressAnnotations)
	return networkingv1.NewIngress(ctx, s.logical("ingress"), &networkingv1.IngressArgs{
		Metadata: meta,
		Spec: &networkingv1.IngressSpecArgs{
			IngressClassName: pulumi.String(s.IngressClassName),
			Tls:              networkingv1.IngressTLSArray{&networkingv1.IngressTLSArgs{Hosts: pulumi.ToStringArray([]string{s.Hostname}), SecretName: pulumi.String(s.TLSSecretName)}},
			Rules: networkingv1.IngressRuleArray{&networkingv1.IngressRuleArgs{
				Host: pulumi.String(s.Hostname), Http: &networkingv1.HTTPIngressRuleValueArgs{Paths: networkingv1.HTTPIngressPathArray{
					&networkingv1.HTTPIngressPathArgs{Path: pulumi.String("/"), PathType: pulumi.String("Prefix"), Backend: &networkingv1.IngressBackendArgs{
						Service: &networkingv1.IngressServiceBackendArgs{Name: pulumi.String(serviceName), Port: &networkingv1.ServiceBackendPortArgs{Number: pulumi.Int(port)}},
					}},
				}},
			}},
		},
	}, s.options(comp, "ingress", pulumi.DependsOn(slices.Concat([]pulumi.Resource{service}, tls)))...)
}
