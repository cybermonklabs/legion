package repocache

import (
	"bytes"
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
	"net"
	"os"
	"sync"
	"time"
)

// CacheCAFileEnv names the variable that points an issue pod's workspace-init at the CA
// certificate the cache's serving certificate chains to, projected from the pod's provisioning
// Secret: every client of the cache dials it over TLS and trusts that CA alone.
const CacheCAFileEnv = "LEGION_REPOSITORY_CACHE_CA_FILE"

// TLSCertFileEnv and TLSKeyFileEnv name the variables that point the cache's container at its
// serving certificate and that certificate's key, projected from the cache's own Secret, the one
// place they are kept.
const (
	TLSCertFileEnv = "LEGION_REPOSITORY_CACHE_TLS_CERT_FILE"
	TLSKeyFileEnv  = "LEGION_REPOSITORY_CACHE_TLS_KEY_FILE"
)

// TLS is a cache's TLS material, each part PEM: the CA certificate its clients trust and that CA's
// key, and the serving certificate the CA signed with that certificate's key. The CA's key stays in
// the cache's own Secret, which no pod projects it from: the daemon signs a new serving
// certificate under the same CA as the old one nears its end (IssueLeaf), so the CA every issue
// pod holds stays good across the renewal.
type TLS struct {
	CA    []byte
	CAKey []byte
	Cert  []byte
	Key   []byte
}

// caLife is how long a CA is valid, leafLife how long a serving certificate is, and leafRenewal
// how long before a serving certificate's end Check refuses it, so it is signed again while the
// old one still serves. CheckCA refuses a CA that a new serving certificate would outlive.
const (
	caLife      = 20 * 365 * 24 * time.Hour
	leafLife    = 365 * 24 * time.Hour
	leafRenewal = 30 * 24 * time.Hour
)

// NewTLS makes a CA (NewCA) and a serving certificate it signs for names (IssueLeaf), each a DNS
// name or an IP address.
func NewTLS(now time.Time, names ...string) (TLS, error) {
	if len(names) == 0 {
		return TLS{}, errors.New("a repository cache's certificate names at least one host")
	}
	ca, err := NewCA(now, names[0])
	if err != nil {
		return TLS{}, err
	}
	return ca.IssueLeaf(now, names...)
}

// NewCA is a new CA for the cache that serves name, with its key and no serving certificate, valid
// from an hour before now for caLife.
func NewCA(now time.Time, name string) (TLS, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return TLS{}, err
	}
	template := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "legion repository cache CA " + name},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(caLife),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return TLS{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return TLS{}, err
	}
	return TLS{
		CA:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		CAKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	}, nil
}

// IssueLeaf is m with a new serving certificate for names, each a DNS name or an IP address, and
// its new key, signed by m's CA, valid from an hour before now for leafLife; the CA's bytes are
// m's own.
func (m TLS) IssueLeaf(now time.Time, names ...string) (TLS, error) {
	if len(names) == 0 {
		return TLS{}, errors.New("a repository cache's certificate names at least one host")
	}
	ca, caKey, err := m.authority()
	if err != nil {
		return TLS{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return TLS{}, err
	}
	leaf := &x509.Certificate{
		Subject:   pkix.Name{CommonName: names[0]},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(leafLife),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, name := range names {
		if ip := net.ParseIP(name); ip != nil {
			leaf.IPAddresses = append(leaf.IPAddresses, ip)
		} else {
			leaf.DNSNames = append(leaf.DNSNames, name)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		return TLS{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return TLS{}, err
	}
	m.Cert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	m.Key = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return m, nil
}

// authority is m's CA certificate and its key, parsed; an error when either does not parse or the
// key is not the certificate's.
func (m TLS) authority() (*x509.Certificate, crypto.Signer, error) {
	if _, err := CAPool(m.CA); err != nil {
		return nil, nil, err
	}
	block, _ := pem.Decode(m.CA)
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, err
	}
	keyBlock, rest := pem.Decode(m.CAKey)
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, nil, errors.New("the repository cache's CA key is not one PEM private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("the repository cache's CA key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || !key.PublicKey.Equal(ca.PublicKey) {
		return nil, nil, errors.New("the repository cache's CA key is not its CA certificate's")
	}
	return ca, key, nil
}

// CheckCA is why m's CA cannot sign a serving certificate now, or nil: its certificate and key are
// a pair, and the CA is valid now and for a whole leafLife after.
func (m TLS) CheckCA(now time.Time) error {
	ca, _, err := m.authority()
	if err != nil {
		return err
	}
	if now.Before(ca.NotBefore) || now.Add(leafLife).After(ca.NotAfter) {
		return fmt.Errorf("the repository cache's CA is valid from %s to %s, not now and for a serving certificate's life after", ca.NotBefore.UTC().Format(time.RFC3339), ca.NotAfter.UTC().Format(time.RFC3339))
	}
	return nil
}

// Check is why m's serving certificate cannot serve name for leafRenewal from now, or nil: its CA
// is one certificate, its serving certificate and key are a pair, and that certificate chains to
// the CA for name, valid now and still valid leafRenewal from now.
func (m TLS) Check(now time.Time, name string) error {
	roots, err := CAPool(m.CA)
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(m.Cert, m.Key)
	if err != nil {
		return fmt.Errorf("the repository cache's certificate and key are no pair: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	for _, at := range []time.Time{now, now.Add(leafRenewal)} {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: at}); err != nil {
			return fmt.Errorf("the repository cache's certificate does not serve %s at %s: %w", name, at.UTC().Format(time.RFC3339), err)
		}
	}
	return nil
}

// CAPool is the pool of the one CA certificate ca holds, PEM; an error when ca holds anything
// else.
func CAPool(ca []byte) (*x509.CertPool, error) {
	block, rest := pem.Decode(ca)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("the repository cache's CA is not one PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("the repository cache's CA: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("the repository cache's CA certificate is no CA")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return pool, nil
}

// servingCertificate answers the certificate in certFile and its key in keyFile as they stand at
// each handshake, parsed again only when their bytes change: the kubelet rewrites both files when
// the cache's Secret changes, and a cache that read them once would go on serving a certificate
// its clients' CA no longer signs.
type servingCertificate struct {
	certFile, keyFile string
	mu                sync.Mutex
	cert, key         []byte
	pair              *tls.Certificate
}

func (s *servingCertificate) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	cert, err := os.ReadFile(s.certFile)
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(s.keyFile)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pair != nil && bytes.Equal(cert, s.cert) && bytes.Equal(key, s.key) {
		return s.pair, nil
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, fmt.Errorf("the repository cache's certificate %s and key %s: %w", s.certFile, s.keyFile, err)
	}
	s.cert, s.key, s.pair = cert, key, &pair
	return s.pair, nil
}

// serverTLS is the TLS every route of the cache is served over: its serving certificate as the
// files hold it at each handshake (servingCertificate), TLS 1.2 at the least. It reads the pair
// once before it answers, so a cache whose files do not hold one refuses to start.
func serverTLS(certFile, keyFile string) (*tls.Config, error) {
	serving := &servingCertificate{certFile: certFile, keyFile: keyFile}
	if _, err := serving.get(nil); err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: serving.get}, nil
}
