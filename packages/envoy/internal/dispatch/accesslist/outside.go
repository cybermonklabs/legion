package accesslist

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
)

const (
	documentForm                  = 1
	besideType   jose.ContentType = "dispatch-access-beside+jwt"
)

var errUnreadable = errors.New("the access list outside the database is in no form that this build reads")

type document struct {
	Form   int               `json:"form"`
	Record accesswire.Record `json:"record"`
	List   []byte            `json:"list"`
	Beside string            `json:"beside"`
}

type beside struct {
	Number    int64   `json:"number"`
	Hash      string  `json:"hash"`
	Confirmed int64   `json:"confirmed"`
	Known     []known `json:"known"`
}

type outside struct {
	revision        uint64
	record          accesswire.Record
	signed, current bool
}

func (o outside) absent() bool { return o.record.Number() == 0 }

func (o outside) holds(list numbered) bool {
	return o.current && o.record.Number() == list.number && o.record.Hash() == list.hash
}

type unknownError struct{ outside outside }

func (unknownError) Error() string {
	return "the database does not know the access list that stands outside it"
}

func (k *Keeper) readOutside(ctx context.Context) (outside, error) {
	if !k.config.Outside.Connected() {
		return outside{}, errNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, k.waits.read)
	defer cancel()
	value, revision, err := k.config.Outside.Read(ctx)
	if err != nil {
		return outside{}, err
	}
	if len(value) == 0 {
		return outside{revision: revision}, nil
	}
	return k.signature.open(value, revision)
}

func (k *Keeper) replaceOutside(ctx context.Context, tx pgx.Tx, stands outside, list numbered) error {
	earlier, err := readBeside(ctx, tx, list)
	if err != nil {
		return err
	}
	value, err := k.signature.write(list, earlier)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, k.waits.write)
	defer cancel()
	return k.config.Outside.Write(ctx, value, stands.revision)
}

type signature struct {
	signer       accesswire.Signer
	key          *ecdsa.PrivateKey
	any, current accesswire.Keys
}

func newSignature(key *ecdsa.PrivateKey, old []*ecdsa.PublicKey) (signature, error) {
	signer, err := accesswire.NewSigner(key)
	if err != nil {
		return signature{}, err
	}
	current, err := accesswire.NewKeys(&key.PublicKey)
	if err != nil {
		return signature{}, err
	}
	any, err := accesswire.NewKeys(append([]*ecdsa.PublicKey{&key.PublicKey}, old...)...)
	if err != nil {
		return signature{}, err
	}
	return signature{signer: signer, key: key, any: any, current: current}, nil
}

func (s signature) write(list numbered, earlier beside) ([]byte, error) {
	record, err := s.signer.Record(list.number, list.body)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(earlier)
	if err != nil {
		return nil, err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: s.key}, (&jose.SignerOptions{}).WithType(besideType))
	if err != nil {
		return nil, fmt.Errorf("sign what stands beside the access list: %w", err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		return nil, fmt.Errorf("sign what stands beside the access list: %w", err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		return nil, fmt.Errorf("sign what stands beside the access list: %w", err)
	}
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(list.body); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return json.Marshal(document{Form: documentForm, Record: record, List: packed.Bytes(), Beside: compact})
}

func (s signature) open(value []byte, revision uint64) (outside, error) {
	var read document
	if err := json.Unmarshal(value, &read); err != nil || read.Form != documentForm || read.Record.Number() == 0 {
		return outside{}, errUnreadable
	}
	unpacked, err := gzip.NewReader(bytes.NewReader(read.List))
	if err != nil {
		return outside{}, errUnreadable
	}
	body, err := io.ReadAll(io.LimitReader(unpacked, accesswire.MaxListBytes+1))
	if err != nil {
		return outside{}, errUnreadable
	}
	if _, err := accesswire.Open(read.Record, body); err != nil {
		return outside{}, errUnreadable
	}
	return outside{
		revision: revision,
		record:   read.Record,
		signed:   s.any.VerifyRecord(read.Record) == nil,
		current:  s.current.VerifyRecord(read.Record) == nil && s.signedBeside(read),
	}, nil
}

func (s signature) signedBeside(read document) bool {
	signed, err := jose.ParseSignedCompact(read.Beside, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return false
	}
	if typ, _ := signed.Signatures[0].Protected.ExtraHeaders[jose.HeaderType].(string); typ != string(besideType) {
		return false
	}
	payload, err := signed.Verify(&s.key.PublicKey)
	if err != nil {
		return false
	}
	var earlier beside
	return json.Unmarshal(payload, &earlier) == nil && earlier.Number == read.Record.Number() && earlier.Hash == read.Record.Hash()
}
