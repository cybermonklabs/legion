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
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/sjawhar/envoy/internal/cipher/kmssign"
	"github.com/sjawhar/envoy/internal/testgrpc"
	"github.com/sjawhar/envoy/internal/testwait"
)

type Fault int

const (
	NoFault Fault = iota
	Hang
	DigestUnverified
	OtherVersion
	SignatureCorrupted
	PEMCorrupted
	SealedCRCWrong
	OpenedCRCWrong
	AADUnverified
)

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

type hold struct {
	arrived, released chan struct{}
}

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

func Start(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, keys: map[string]*rsa.PrivateKey{}}
	server := grpc.NewServer()
	kmspb.RegisterKeyManagementServiceServer(server, s)
	s.addr = testgrpc.Serve(t, server)
	return s
}

func (s *Server) Client() *kmssign.Client {
	client := &kmssign.Client{Timeout: testwait.PastTheRun, Options: []option.ClientOption{
		option.WithEndpoint(s.addr),
		option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
		option.WithGRPCDialOption(grpc.WithChainUnaryInterceptor(untilGiveUp(s.t))),
	}}
	s.t.Cleanup(func() { _ = client.Close() })
	return client
}

// untilGiveUp ends a call that has no answer at the test's give-up, and fails the test: kmssign
// gives the test the error it gives for an answer it refused. The call ends with Aborted, since the
// Cloud KMS client sends one that ended with DeadlineExceeded again until its own context ends.
func untilGiveUp(t testing.TB) grpc.UnaryClientInterceptor {
	end, bounded := testwait.GiveUpAt(t)
	var mu sync.Mutex
	ended := false
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		ended = true
	})
	fail := func(silent error) {
		mu.Lock()
		defer mu.Unlock()
		if !ended {
			t.Error(silent)
		}
	}
	return func(ctx context.Context, method string, request, reply any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, options ...grpc.CallOption) error {
		if !bounded {
			return invoke(ctx, method, request, reply, conn, options...)
		}
		ctx, cancel := context.WithDeadline(ctx, end)
		defer cancel()
		err := invoke(ctx, method, request, reply, conn, options...)
		if err != nil && !time.Now().Before(end) {
			silent := status.Errorf(codes.Aborted, "%s had no answer when the test gave up: %v", method, err)
			fail(silent)
			return silent
		}
		return err
	}
}

func (s *Server) AddVersion(version string, key *rsa.PrivateKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys[version] = key
}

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

func (s *Server) Refuse(code codes.Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusal = code
}

func (s *Server) SetFault(fault Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = fault
}

func (s *Server) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.asked...)
}

func (s *Server) SetPublicKeyPEM(version, pemText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.publicPEM == nil {
		s.publicPEM = map[string]string{}
	}
	s.publicPEM[version] = pemText
}

func (s *Server) RefusePublicKey(code codes.Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyRefusal = code
}

func (s *Server) SetPublicKeyFault(fault Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyFault = fault
}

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
