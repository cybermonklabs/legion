// Command sessionrequest sends one GET request with this process's broker credential and prints
// the HTTP status and a fixed verdict. The Dispatch token files serve the request where either
// file variable is set. Otherwise, it uses the environment's session credential.
package main

import (
	"errors"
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
	flags.SetOutput(io.Discard)
	session := flags.String("session", "", "the session the trade names")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: sessionrequest [-session NAME] URL")
		return 2
	}
	target := flags.Arg(0)
	transport, err := credential(target, *session)
	if err != nil {
		fmt.Fprintln(stderr, "could not configure the request credential")
		return 3
	}
	client := &http.Client{Transport: transport, Timeout: time.Minute}
	response, err := client.Get(target)
	if err != nil {
		var refusal *cipherclient.RefusedError
		if cipherclient.IsFinalRefusal(err) || errors.As(err, &refusal) {
			fmt.Fprintln(stderr, "the broker refused the trade")
			return 5
		}
		fmt.Fprintln(stderr, "the request failed")
		return 4
	}
	defer response.Body.Close()
	fmt.Fprintf(stdout, "%d %s\n", response.StatusCode, http.StatusText(response.StatusCode))
	if response.StatusCode/100 != 2 {
		fmt.Fprintln(stdout, "request failed")
		return 1
	}
	fmt.Fprintln(stdout, "request succeeded")
	return 0
}

func credential(target, session string) (http.RoundTripper, error) {
	files, set, err := cipherclient.DispatchTokenFiles(os.Getenv)
	if err != nil {
		return nil, err
	}
	if set {
		return cipherclient.NewTokenFilesTransport(files, nil)
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
		Getenv: os.Getenv, Origin: parsed.Scheme + "://" + parsed.Host, Session: session, UserAgent: "sessionrequest",
	})
	if err != nil {
		return nil, err
	}
	return credential.Transport(nil), nil
}
