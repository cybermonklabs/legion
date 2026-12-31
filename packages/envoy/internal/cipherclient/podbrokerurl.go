package cipherclient

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/http/httpguts"
)

var podBrokerURLLabel = regexp.MustCompile(`^[a-zA-Z0-9_]([-a-zA-Z0-9_]*[a-zA-Z0-9_])?$`)

// PodBrokerURLRefusal is the rule that raw, the broker URL a pod's environment carries for the
// credential the pod sends to the broker, breaks, or nil: Kubernetes expands no part of it ($( or
// $$), it names a DNS host or an IP address whose HTTP authority net/http writes and dials alike,
// TrustedBrokerURL holds, and it names no port or a port from 1 to 65535. The deployment component
// and Dispatch's startup hold such a URL to this one rule.
func PodBrokerURLRefusal(raw string) error {
	if strings.Contains(raw, "$(") || strings.Contains(raw, "$$") {
		return errors.New("must not contain Kubernetes environment expansion syntax")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("must be an absolute URL")
	}
	if !validPodBrokerHost(parsed) {
		return errors.New("must name a DNS host or IP address with a consistent HTTP authority")
	}
	if !TrustedBrokerURL(raw) {
		return errors.New("must be an https URL, or http on a loopback host")
	}
	if port := parsed.Port(); port != "" || strings.HasSuffix(parsed.Host, ":") {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return errors.New("must omit the port or specify a port from 1 to 65535")
		}
	}
	return nil
}

func validPodBrokerHost(parsed *url.URL) bool {
	host := parsed.Hostname()
	if strings.HasPrefix(parsed.Host, "[") {
		_, _, err := net.SplitHostPort(net.JoinHostPort(host, "0"))
		return err == nil && httpguts.ValidHostHeader(parsed.Host) && strings.Count(host, "%") <= 1
	}
	if strings.ContainsFunc(host, func(c rune) bool { return c > unicode.MaxASCII }) {
		host = podBrokerDNSHost(parsed)
	} else if !httpguts.ValidHostHeader(parsed.Host) {
		return false
	}
	if strings.Trim(host, "0123456789.") == "" {
		_, err := netip.ParseAddr(host)
		return err == nil
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) > 63 || !podBrokerURLLabel.MatchString(label) {
			return false
		}
	}
	return true
}

type podBrokerDialAddress string

func (podBrokerDialAddress) Error() string {
	return "stopped before connecting to the broker"
}

func podBrokerDNSHost(parsed *url.URL) string {
	request := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: parsed.Scheme, Host: parsed.Host},
		Header: make(http.Header),
	}
	var wire bytes.Buffer
	if err := request.Write(&wire); err != nil {
		return ""
	}
	written, err := http.ReadRequest(bufio.NewReader(&wire))
	if err != nil {
		return ""
	}
	wireHost := (&url.URL{Host: written.Host}).Hostname()
	transport := &http.Transport{
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			return nil, podBrokerDialAddress(address)
		},
	}
	_, err = transport.RoundTrip(request)
	dial, ok := errors.AsType[podBrokerDialAddress](err)
	if !ok {
		return ""
	}
	dialHost, _, err := net.SplitHostPort(string(dial))
	if err != nil || dialHost != wireHost {
		return ""
	}
	return dialHost
}
