// Package kmssigntest is a fake Cloud KMS for tests: a gRPC server on a loopback port that answers
// AsymmetricSign and GetPublicKey with the RSA keys a test adds under key version names, and a
// kmssign.Client connected to it. It answers as Cloud KMS does where nothing is set (the request's
// digest checksum verified, the key version named, the signature's and the PEM's checksums given),
// and each fault a test sets changes one part of that answer.
package kmssigntest

import (
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"hash/crc32"
	"net"
	"sync"
	"testing"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/sjawhar/envoy/internal/cipher/kmssign"
)

// Fault is one way the fake answers AsymmetricSign or GetPublicKey other than Cloud KMS's own whole
// answer.
type Fault int

const (
	// NoFault answers as Cloud KMS does.
	NoFault Fault = iota
	// Hang answers nothing until the call's context ends.
	Hang
	// DigestUnverified answers a signature without saying it verified the digest's checksum.
	DigestUnverified
	// OtherVersion answers with another key version's name than the one asked for.
	OtherVersion
	// SignatureCorrupted answers a signature whose checksum does not match it.
	SignatureCorrupted
	// PEMCorrupted answers a public key whose PEM does not match its checksum.
	PEMCorrupted
	// SealedCRCWrong corrupts Encrypt's ciphertext checksum.
	SealedCRCWrong
	// OpenedCRCWrong corrupts Decrypt's plaintext checksum.
	OpenedCRCWrong
	// AADUnverified suppresses the AAD checksum acknowledgement from Encrypt.
	AADUnverified
)

// Server is the fake Cloud KMS.
type Server struct {
	kmspb.UnimplementedKeyManagementServiceServer
	addr string
	t    testing.TB

	mu           sync.Mutex
	keys         map[string]*rsa.PrivateKey
	refusal      codes.Code
	fault        Fault
	asked        []string
	held         map[string]hold
	publicPEM    map[string]string
	keyRefusal   codes.Code
	keyFault     Fault
	keysAsked    []string
	sealingKeys  map[string]cipher.AEAD
	sealingFault Fault
}

// hold is one Hold of a key version: arrived is closed when a signature of it reaches the fake, and
// released when the test lets it answer.
type hold struct {
	arrived, released chan struct{}
}

// Hold makes the next AsymmetricSign of version wait, once it has arrived, until release is
// called or its call ends. arrived is closed when that call reaches the fake.
func (s *Server) Hold(version string) (arrived <-chan struct{}, release func()) {
	h := hold{arrived: make(chan struct{}), released: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = map[string]hold{}
	}
	s.held[version] = h
	return h.arrived, sync.OnceFunc(func() { close(h.released) })
}

// Start serves a fake Cloud KMS for the rest of t, holding no key until the test adds one.
func Start(t testing.TB) *Server {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{addr: listener.Addr().String(), t: t, keys: map[string]*rsa.PrivateKey{}}
	server := grpc.NewServer()
	kmspb.RegisterKeyManagementServiceServer(server, s)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return s
}

// Client is a kmssign.Client that signs at s, with no credential, closed when the test ends.
func (s *Server) Client() *kmssign.Client {
	client := &kmssign.Client{Options: []option.ClientOption{
		option.WithEndpoint(s.addr),
		option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
	}}
	s.t.Cleanup(func() { _ = client.Close() })
	return client
}

// AddVersion makes s sign with key under the key version name version.
func (s *Server) AddVersion(version string, key *rsa.PrivateKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys[version] = key
}

// AddSealingKey creates a synthetic symmetric key under name.
func (s *Server) AddSealingKey(name string) {
	s.t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		s.t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		s.t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealingKeys == nil {
		s.sealingKeys = make(map[string]cipher.AEAD)
	}
	s.sealingKeys[name] = aead
}

// SetSealingFault changes subsequent encryption and decryption answers.
func (s *Server) SetSealingFault(f Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sealingFault = f
}

func (s *Server) sealing(key string) (cipher.AEAD, Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sealingKeys[key], s.sealingFault
}

func (s *Server) Encrypt(_ context.Context, req *kmspb.EncryptRequest) (*kmspb.EncryptResponse, error) {
	key, fault := s.sealing(req.GetName())
	if key == nil {
		return nil, status.Error(codes.NotFound, "no such sealing key")
	}
	aad := req.GetAdditionalAuthenticatedData()
	plain := req.GetPlaintext()
	if !validChecksum(req.GetAdditionalAuthenticatedDataCrc32C(), aad) || !validChecksum(req.GetPlaintextCrc32C(), plain) {
		return nil, status.Error(codes.InvalidArgument, "invalid encryption request checksum")
	}
	ciphertext := key.Seal(nil, nil, plain, aad)
	crc := checksum(ciphertext)
	if fault == SealedCRCWrong {
		crc.Value++
	}
	return &kmspb.EncryptResponse{Name: req.GetName() + "/cryptoKeyVersions/1", Ciphertext: ciphertext, CiphertextCrc32C: crc,
		VerifiedPlaintextCrc32C: true, VerifiedAdditionalAuthenticatedDataCrc32C: fault != AADUnverified}, nil
}

func (s *Server) Decrypt(_ context.Context, req *kmspb.DecryptRequest) (*kmspb.DecryptResponse, error) {
	key, fault := s.sealing(req.GetName())
	if key == nil {
		return nil, status.Error(codes.NotFound, "no such sealing key")
	}
	aad := req.GetAdditionalAuthenticatedData()
	ciphertext := req.GetCiphertext()
	if !validChecksum(req.GetAdditionalAuthenticatedDataCrc32C(), aad) || !validChecksum(req.GetCiphertextCrc32C(), ciphertext) {
		return nil, status.Error(codes.InvalidArgument, "invalid decryption request checksum")
	}
	plain, err := key.Open(nil, nil, ciphertext, aad)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "ciphertext could not be opened")
	}
	crc := checksum(plain)
	if fault == OpenedCRCWrong {
		crc.Value++
	}
	return &kmspb.DecryptResponse{Plaintext: plain, PlaintextCrc32C: crc}, nil
}

func validChecksum(got *wrapperspb.Int64Value, data []byte) bool {
	return got != nil && got.Value == int64(crc32.Checksum(data, castagnoli))
}

// Refuse makes s answer every later AsymmetricSign with code, codes.OK answering again.
func (s *Server) Refuse(code codes.Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusal = code
}

// SetFault makes s answer every later AsymmetricSign with fault.
func (s *Server) SetFault(fault Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = fault
}

// Asked is the key version each AsymmetricSign named, in order.
func (s *Server) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.asked...)
}

// SetPublicKeyPEM makes s answer GetPublicKey of version with pemText, whether or not s holds a key
// of that version.
func (s *Server) SetPublicKeyPEM(version, pemText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.publicPEM == nil {
		s.publicPEM = map[string]string{}
	}
	s.publicPEM[version] = pemText
}

// RefusePublicKey makes s answer every later GetPublicKey with code, codes.OK answering again.
func (s *Server) RefusePublicKey(code codes.Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyRefusal = code
}

// SetPublicKeyFault makes s answer every later GetPublicKey with fault.
func (s *Server) SetPublicKeyFault(fault Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyFault = fault
}

// PublicKeysAsked is the key version each GetPublicKey named, in order.
func (s *Server) PublicKeysAsked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.keysAsked...)
}

func (s *Server) GetPublicKey(ctx context.Context, req *kmspb.GetPublicKeyRequest) (*kmspb.PublicKey, error) {
	s.mu.Lock()
	s.keysAsked = append(s.keysAsked, req.GetName())
	pemText, set := s.publicPEM[req.GetName()]
	key, refusal, fault := s.keys[req.GetName()], s.keyRefusal, s.keyFault
	s.mu.Unlock()
	switch {
	case refusal != codes.OK:
		return nil, status.Error(refusal, "refused by the fake Cloud KMS")
	case fault == Hang:
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	case !set && key == nil:
		return nil, status.Error(codes.NotFound, "no such key version")
	case !set:
		der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			return nil, status.Error(codes.Internal, "encode the public key")
		}
		pemText = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	answer := &kmspb.PublicKey{
		Pem:             pemText,
		PemCrc32C:       checksum([]byte(pemText)),
		Name:            req.GetName(),
		Algorithm:       kmspb.CryptoKeyVersion_RSA_SIGN_PKCS1_2048_SHA256,
		ProtectionLevel: kmspb.ProtectionLevel_HSM,
	}
	switch fault {
	case OtherVersion:
		answer.Name = req.GetName() + "0"
	case PEMCorrupted:
		answer.PemCrc32C = wrapperspb.Int64(answer.GetPemCrc32C().GetValue() + 1)
	}
	return answer, nil
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func checksum(data []byte) *wrapperspb.Int64Value {
	return wrapperspb.Int64(int64(crc32.Checksum(data, castagnoli)))
}

// AsymmetricSign signs the request's SHA-256 digest with the key of the version it names.
func (s *Server) AsymmetricSign(ctx context.Context, req *kmspb.AsymmetricSignRequest) (*kmspb.AsymmetricSignResponse, error) {
	s.mu.Lock()
	s.asked = append(s.asked, req.GetName())
	key, refusal, fault := s.keys[req.GetName()], s.refusal, s.fault
	h, held := s.held[req.GetName()]
	delete(s.held, req.GetName())
	s.mu.Unlock()
	if held {
		close(h.arrived)
		select {
		case <-h.released:
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}
	if refusal != codes.OK {
		return nil, status.Error(refusal, "refused by the fake Cloud KMS")
	}
	if fault == Hang {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if key == nil {
		return nil, status.Error(codes.NotFound, "no such key version")
	}
	digest := req.GetDigest().GetSha256()
	if len(digest) != 32 {
		return nil, status.Error(codes.InvalidArgument, "the digest is no SHA-256 digest")
	}
	verified := req.GetDigestCrc32C() != nil
	if verified && req.GetDigestCrc32C().GetValue() != checksum(digest).GetValue() {
		return nil, status.Error(codes.InvalidArgument, "the digest does not match its checksum")
	}
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest)
	if err != nil {
		return nil, status.Error(codes.Internal, "sign")
	}
	answer := &kmspb.AsymmetricSignResponse{
		Name:                 req.GetName(),
		Signature:            signature,
		SignatureCrc32C:      checksum(signature),
		VerifiedDigestCrc32C: verified,
	}
	switch fault {
	case DigestUnverified:
		answer.VerifiedDigestCrc32C = false
	case OtherVersion:
		answer.Name = req.GetName() + "0"
	case SignatureCorrupted:
		answer.SignatureCrc32C = wrapperspb.Int64(answer.GetSignatureCrc32C().GetValue() + 1)
	}
	return answer, nil
}
