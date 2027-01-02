package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	kubev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	kubeexec "k8s.io/client-go/util/exec"
	"k8s.io/streaming/pkg/httpstream"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
)

func newControllerExecCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exec --namespace <namespace> --pod <pod> --container <container> -- <command> [args...]",
		Short: "run a command in a named Kubernetes pod using the controller pod's identity",
	}
	namespace := cmd.Flags().String("namespace", "", "namespace of the target pod")
	pod := cmd.Flags().String("pod", "", "name of the target pod")
	container := cmd.Flags().String("container", "", "name of the target container")
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		argv, err := afterDash(cmd, args)
		if err != nil {
			return clicmd.UsageError{Err: err}
		}
		if len(argv) == 0 || argv[0] == "" {
			return clicmd.UsageError{Err: errors.New("give a command to run after --")}
		}
		if *namespace == "" || *pod == "" || *container == "" {
			return clicmd.UsageError{Err: errors.New("give --namespace, --pod and --container")}
		}
		return nil
	}
	cmd.RunE = func(cmd *cobra.Command, argv []string) error {
		project := os.Getenv("LEGION_PROJECT")
		if project == "" {
			return errors.New("LEGION_PROJECT is not set: run this command in the controller's own session")
		}
		config, err := rest.InClusterConfig()
		if err != nil {
			return fmt.Errorf("load the pod's Kubernetes credentials: %w", err)
		}
		if err := checkControllerExecPod(cmd.Context(), config, *namespace, *pod, project); err != nil {
			return err
		}
		streams := remotecommand.StreamOptions{
			Stdin:  cmd.InOrStdin(),
			Stdout: cmd.OutOrStdout(),
			Stderr: stderr,
		}
		return controllerExec(cmd.Context(), config, *namespace, *pod, *container, argv, streams)
	}
	return cmd
}

func checkControllerExecPod(ctx context.Context, config *rest.Config, namespace, pod, project string) error {
	client, err := kubev1.NewForConfig(config)
	if err != nil {
		return err
	}
	target, err := client.Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the exec target pod: %w", err)
	}
	if target.Labels["legion.dev/project"] != project {
		return kubeerrors.NewForbidden(schema.GroupResource{Resource: "pods"}, pod,
			fmt.Errorf("the %s controller may exec only into pods labelled legion.dev/project=%s", project, project))
	}
	return nil
}

func controllerExec(ctx context.Context, config *rest.Config, namespace, pod, container string, argv []string, streams remotecommand.StreamOptions) error {
	client, err := kubev1.NewForConfig(config)
	if err != nil {
		return err
	}
	request := client.RESTClient().Post().Namespace(namespace).Resource("pods").Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   argv,
			Stdin:     streams.Stdin != nil,
			Stdout:    streams.Stdout != nil,
			Stderr:    streams.Stderr != nil,
		}, scheme.ParameterCodec)
	if err := request.Error(); err != nil {
		return err
	}
	endpoint := request.URL()
	websocket, err := remotecommand.NewWebSocketExecutor(config, http.MethodGet, endpoint.String())
	if err != nil {
		return err
	}
	transport, upgrader, err := spdy.RoundTripperFor(config)
	if err != nil {
		return err
	}
	fallback, err := remotecommand.NewSPDYExecutorRejectRedirects(transport, upgrader, http.MethodPost, endpoint)
	if err != nil {
		return err
	}
	executor, err := remotecommand.NewFallbackExecutor(websocket, fallback, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
	if err != nil {
		return err
	}
	err = executor.StreamWithContext(ctx, streams)
	if err != nil {
		if status, interrupted := signalled(ctx); interrupted {
			return clicmd.ExitCode(status)
		}
		var exit kubeexec.ExitError
		if errors.As(err, &exit) {
			return clicmd.ExitCode(exit.ExitStatus())
		}
	}
	return err
}
