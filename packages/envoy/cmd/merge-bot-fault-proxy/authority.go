package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// The lives of the proxy's certificates. A rehearsal lasts hours, so a root that the proxy makes
// lasts 30 days, and a leaf a day, signed again an hour before it ends. Each starts an hour back,
// for clock skew between the proxy's pod and the worker's.
const (
	rootLifetime    = 30 * 24 * time.Hour
	leafLifetime    = 24 * time.Hour
	leafRenewBefore = time.Hour
	backdate        = time.Hour
)

// The files of a CA directory (--ca-dir): the root's certificate and its key, and, where the
// proxy has an upstream proxy, the bundle a Dispatch worker names in DISPATCH_BROKER_CA_FILE.
const (
	caCertFile   = "ca.pem"
	caKeyFile    = "ca-key.pem"
	caBundleFile = "broker-ca-bundle.pem"
)

// authority is the proxy's certificate authority: a root, and one leaf per intercepted host. The
// root's name constraints permit only the intercepted hosts' DNS names and no IP address, so the
// key signs for nothing else even if it leaves the pod.
type authority struct {
	cert    *x509.Certificate
	certPEM []byte
	key     crypto.Signer
	clock   clock.Clock

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

// newAuthority makes a root for hosts.
func newAuthority(hosts []string, c clock.Clock) (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := c.Now()
	serial, err := serialNumber()
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:                serial,
		Subject:                     pkix.Name{CommonName: "merge-bot-fault-proxy " + serial.Text(36)},
		NotBefore:                   now.Add(-backdate),
		NotAfter:                    now.Add(rootLifetime),
		IsCA:                        true,
		BasicConstraintsValid:       true,
		MaxPathLenZero:              true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         hosts,
		ExcludedIPRanges:            []*net.IPNet{{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)}, {IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)}},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &authority{
		cert:    cert,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		key:     key,
		clock:   c,
		leaves:  map[string]*tls.Certificate{},
	}, nil
}

// openAuthority reads the root of dir, or makes one for hosts and writes it there when dir holds
// neither file, so a restart of the proxy keeps the root that the worker already trusts. One file
// without the other is an error. Where upstreamCAPEM is not empty it writes caBundleFile too: the
// root and then the upstream proxy's certificates.
func openAuthority(dir string, hosts []string, upstreamCAPEM []byte, c clock.Clock) (*authority, error) {
	certPath, keyPath := filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
	_, certErr := os.Stat(certPath)
	_, keyErr := os.Stat(keyPath)
	var a *authority
	switch {
	case certErr == nil && keyErr == nil:
		loaded, err := loadAuthority(certPath, keyPath, c)
		if err != nil {
			return nil, err
		}
		a = loaded
	case errors.Is(certErr, os.ErrNotExist) && errors.Is(keyErr, os.ErrNotExist):
		made, err := newAuthority(hosts, c)
		if err != nil {
			return nil, err
		}
		if err := made.write(certPath, keyPath); err != nil {
			return nil, err
		}
		a = made
	default:
		return nil, fmt.Errorf("the CA directory %s must hold both %s and %s, or neither: %v, %v", dir, caCertFile, caKeyFile, certErr, keyErr)
	}
	if len(upstreamCAPEM) > 0 {
		bundle := append(append([]byte{}, a.certPEM...), upstreamCAPEM...)
		if err := os.WriteFile(filepath.Join(dir, caBundleFile), bundle, 0o644); err != nil {
			return nil, err
		}
	}
	return a, nil
}

func loadAuthority(certPath, keyPath string, c clock.Clock) (*authority, error) {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, fmt.Errorf("read the proxy's CA from %s and %s: %w", certPath, keyPath, err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, fmt.Errorf("%s is no CA certificate that may sign certificates", certPath)
	}
	key, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("the key in %s cannot sign", keyPath)
	}
	return &authority{
		cert:    cert,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}),
		key:     key,
		clock:   c,
		leaves:  map[string]*tls.Certificate{},
	}, nil
}

func (a *authority) write(certPath, keyPath string) error {
	der, err := x509.MarshalPKCS8PrivateKey(a.key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(certPath, a.certPEM, 0o644)
}

// leaf is host's certificate, signed on first use and again when it nears its end.
func (a *authority) leaf(host string) (*tls.Certificate, error) {
	host = strings.ToLower(host)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock.Now()
	if held, ok := a.leaves[host]; ok && now.Before(held.Leaf.NotAfter.Add(-leafRenewBefore)) {
		return held, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := serialNumber()
	if err != nil {
		return nil, err
	}
	end := now.Add(leafLifetime)
	if end.After(a.cert.NotAfter) {
		end = a.cert.NotAfter
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    now.Add(-backdate),
		NotAfter:     end,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, key.Public(), a.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	signed := &tls.Certificate{Certificate: [][]byte{der, a.cert.Raw}, PrivateKey: key, Leaf: leaf}
	a.leaves[host] = signed
	return signed, nil
}

// pool is a certificate pool that holds the root alone.
func (a *authority) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

func serialNumber() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}
