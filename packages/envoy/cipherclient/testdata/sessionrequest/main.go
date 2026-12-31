// Command sessionrequest sends one GET request to the URL it is given with this process's broker
// credential, and prints the answer's status line and body. The Dispatch token files serve the
// request where DISPATCH_BROKER_TOKEN_FILE or DISPATCH_BROKER_DPOP_KEY_FILE is set; the session
// credential of the environment serves it otherwise, for the session -session names.
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("sessionrequest", flag.ContinueOnError)
	flags.SetOutput(stderr)
	session := flags.String("session", "", "the session the trade names")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: sessionrequest [-session NAME] URL")
		return 2
	}
	target := flags.Arg(0)
	transport, err := credential(target, *session)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	client := &http.Client{Transport: transport, Timeout: time.Minute}
	response, err := client.Get(target)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<12))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s\n%s", response.Status, body)
	return 0
}

func credential(target, session string) (http.RoundTripper, error) {
	files, set, err := cipherclient.DispatchTokenFiles(os.Getenv)
	if err != nil {
		return nil, err
	}
	if set {
		return cipherclient.NewTokenFilesTransport(files, nil), nil
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
		Origin: parsed.Scheme + "://" + parsed.Host, Session: session, UserAgent: "sessionrequest",
	})
	if err != nil {
		return nil, err
	}
	return credential.Transport(nil), nil
}
