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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	rootLifetime    = 30 * 24 * time.Hour
	leafLifetime    = 24 * time.Hour
	leafRenewBefore = time.Hour
	backdate        = time.Hour
)

const (
	caCertFile   = "ca.pem"
	caKeyFile    = "ca-key.pem"
	caBundleFile = "broker-ca-bundle.pem"
)

type authority struct {
	cert    *x509.Certificate
	certPEM []byte
	key     crypto.Signer
	clock   clock.Clock

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

func withRoot(cert *x509.Certificate, key crypto.Signer, c clock.Clock) *authority {
	return &authority{
		cert:    cert,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}),
		key:     key,
		clock:   c,
		leaves:  map[string]*tls.Certificate{},
	}
}

func excludedDomains(hosts []string) []string {
	var excluded []string
	for _, h := range hosts {
		under := slices.ContainsFunc(hosts, func(other string) bool { return strings.HasSuffix(other, "."+h) })
		if !under {
			excluded = append(excluded, "."+h)
		}
	}
	return excluded
}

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
		ExcludedDNSDomains:          excludedDomains(hosts),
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
	return withRoot(cert, key, c), nil
}

func openAuthority(dir string, hosts []string, upstreamCAPEM []byte, c clock.Clock) (*authority, error) {
	certPath, keyPath := filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the CA directory: %w", err)
	}
	_, certErr := os.Stat(certPath)
	_, keyErr := os.Stat(keyPath)
	var a *authority
	switch {
	case certErr == nil && keyErr == nil:
		loaded, err := loadAuthority(certPath, keyPath, c)
		if err == nil {
			err = loaded.fits(hosts)
		}
		if err != nil {
			return nil, fmt.Errorf("%w; remove %s and %s, and the proxy makes a new root", err, certPath, keyPath)
		}
		a = loaded
	case errors.Is(certErr, os.ErrNotExist) && errors.Is(keyErr, os.ErrNotExist):
		made, err := newAuthority(hosts, c)
		if err != nil {
			return nil, err
		}
		if err := writeFile(keyPath, made.keyPEM(), 0o600); err != nil {
			return nil, err
		}
		if err := writeFile(certPath, made.certPEM, 0o644); err != nil {
			return nil, err
		}
		a = made
	default:
		return nil, fmt.Errorf("the CA directory %s must hold both %s and %s, or neither: %v, %v", dir, caCertFile, caKeyFile, certErr, keyErr)
	}
	if len(upstreamCAPEM) > 0 {
		bundle := append(append([]byte{}, a.certPEM...), upstreamCAPEM...)
		if err := writeFile(filepath.Join(dir, caBundleFile), bundle, 0o644); err != nil {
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
	return withRoot(cert, key, c), nil
}

func (a *authority) fits(hosts []string) error {
	now := a.clock.Now()
	if now.Before(a.cert.NotBefore) || now.Add(leafLifetime).After(a.cert.NotAfter) {
		return fmt.Errorf("the proxy's root is valid from %s to %s, and a leaf signed now must stay valid until %s",
			a.cert.NotBefore.UTC().Format(time.RFC3339), a.cert.NotAfter.UTC().Format(time.RFC3339), now.Add(leafLifetime).UTC().Format(time.RFC3339))
	}
	if !sameSet(a.cert.PermittedDNSDomains, hosts) || !sameSet(a.cert.ExcludedDNSDomains, excludedDomains(hosts)) {
		return fmt.Errorf("the proxy's root permits DNS names %v and excludes %v, not those of the hosts %v", a.cert.PermittedDNSDomains, a.cert.ExcludedDNSDomains, hosts)
	}
	for _, host := range hosts {
		leaf, err := a.leaf(host)
		if err != nil {
			return fmt.Errorf("sign a leaf for %s: %w", host, err)
		}
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: a.pool(), CurrentTime: now}); err != nil {
			return fmt.Errorf("a leaf for %s does not verify by the proxy's root: %w", host, err)
		}
	}
	return nil
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

func (a *authority) keyPEM() []byte {
	der, err := x509.MarshalPKCS8PrivateKey(a.key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := temp.Name()
	_, err = temp.Write(data)
	if err == nil {
		err = temp.Chmod(mode)
	}
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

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

func (a *authority) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

func serialNumber() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}
