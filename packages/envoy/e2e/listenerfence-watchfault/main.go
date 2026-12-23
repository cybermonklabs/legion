// listener-fence retires one admitted listener Pod. Run it under that serving
// namespace's fencer ServiceAccount, never under a publisher or general operator.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr,"listener-fence:",err)
		os.Exit(1)
	}
}

func run() error {
	broker := flag.String("broker", "", "HTTPS origin of the authoritative broker")
	publisher := flag.String("publisher", "", "exact broker-issued publisher admission UUID")
	brokerToken := flag.String("broker-token-file", "", "fencer's projected service-account token for the broker audience")
	grace := flag.Int64("grace-seconds", 40, "positive Kubernetes deletion grace period")
	timeout := flag.Duration("timeout", 3*time.Minute, "maximum duration of the single Pod watch and stop")
	flag.Parse()
	origin, err := url.Parse(*broker)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") || *publisher == "" || *brokerToken == "" || *grace <= 0 || *timeout <= 0 || flag.NArg() != 0 {
		return errors.New("require -broker HTTPS origin, -publisher UUID, -broker-token-file, positive grace and timeout")
	}
	const serviceAccount = "/var/run/secrets/kubernetes.io/serviceaccount/"
	roots := x509.NewCertPool()
	ca, err := os.ReadFile(serviceAccount+"ca.crt")
	if err != nil || !roots.AppendCertsFromPEM(ca) { return errors.New("cannot read the mounted Kubernetes API CA") }
	noRedirects := func(*http.Request,[]*http.Request) error { return http.ErrUseLastResponse }
	kube := podAPI{"https://kubernetes.default.svc", &http.Client{
		Transport:&http.Transport{TLSClientConfig:&tls.Config{RootCAs:roots,MinVersion:tls.VersionTLS12},ForceAttemptHTTP2:true},
		CheckRedirect:noRedirects,
	}, readToken(serviceAccount+"token")}
	kube.client.Transport = fixtureWatchFault(kube.client.Transport)
	brokerClient := &http.Client{CheckRedirect:noRedirects}
	ctx,cancel := context.WithTimeout(context.Background(),*timeout)
	defer cancel()
	endpoint := strings.TrimRight(origin.String(),"/")+oauthwire.DeliveryFencePath
	post := func(input oauthwire.DeliveryFenceRequest) (oauthwire.DeliveryFenceResponse,error) {
		return fencePost(ctx,brokerClient,endpoint,readToken(*brokerToken),input)
	}
	start,err := post(oauthwire.DeliveryFenceRequest{Publisher:*publisher})
	if err != nil { return err }
	if !start.Fenced {
		receipt,err := kube.stop(ctx,start.Target,*grace)
		if err != nil { return fmt.Errorf("Pod UID %s retired for admission; stop remains unknown: %w",start.Target.UID,err) }
		done,err := post(oauthwire.DeliveryFenceRequest{Publisher:*publisher,Receipt:&receipt})
		if err != nil { return err }
		if !done.Fenced || done.Target != start.Target { return errors.New("broker did not confirm the exact Pod fence") }
	}
	return json.NewEncoder(os.Stdout).Encode(oauthwire.DeliveryFenceResponse{Target:start.Target,Fenced:true})
}

func fencePost(ctx context.Context, client *http.Client, endpoint string, token func() (string,error), input oauthwire.DeliveryFenceRequest) (out oauthwire.DeliveryFenceResponse, err error) {
	encoded,err := json.Marshal(input)
	if err != nil { return out,err }
	raw,err := token()
	if err != nil { return out,err }
	req,err := http.NewRequestWithContext(ctx,http.MethodPost,endpoint,bytes.NewReader(encoded))
	if err != nil { return out,err }
	req.Header.Set("Authorization","Bearer "+raw)
	req.Header.Set("Content-Type","application/json")
	resp,err := client.Do(req)
	if err != nil { return out,err }
	if resp.StatusCode != 200 { resp.Body.Close(); return out,fmt.Errorf("broker fence returned HTTP %d",resp.StatusCode) }
	err = readAPIResult(resp, &out)
	return out, err
}

func readToken(file string) func() (string,error) {
	return func()(string,error) {
		raw,err := os.ReadFile(file)
		if err != nil { return "",err }
		token := strings.TrimSpace(string(raw))
		if token == "" { return "",errors.New("empty service-account token") }
		return token,nil
	}
}
