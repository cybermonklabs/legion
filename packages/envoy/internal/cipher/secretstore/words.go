package secretstore

import "fmt"

// Words is how a store words the failures of its reads for whoever reads them: the broker
// (BrokerWords), which logs them and never prints a service's own text, or the agent-secrets CLI
// (ClientWords), whose store client words its own failures. Each store is built with one. It
// changes how a failure reads and never which reads fail: the broker's store and the CLI's answer
// the same secrets.
type Words interface {
	// Failed is err, the failure of the call what names (the call and its resource).
	Failed(what string, err error) error
	// Missing is err, the store's answer that it holds no such secret or version, as ErrNotFound
	// to errors.Is.
	Missing(err error) error
	// NotText is the refusal of the value at what, which is not requirement ("a non-empty
	// string"), as ErrValueNotText to errors.Is. Neither wording quotes the value.
	NotText(what, requirement string) error
	// OfSecret is err, the failure reading the secret id while listing.
	OfSecret(id string, err error) error
}

// BrokerWords are the broker's: a failure under the call it names, with Reduce applied to it
// first where set (Google Cloud's store keeps the status code alone, never the status message,
// which can quote the request); a missing secret as ErrNotFound itself; a value that is not text
// under the call; a listing's failure on one secret as it stands.
type BrokerWords struct {
	Reduce func(error) error
}

func (b BrokerWords) Failed(what string, err error) error {
	if b.Reduce != nil {
		err = b.Reduce(err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func (BrokerWords) Missing(error) error { return ErrNotFound }

func (BrokerWords) NotText(what, _ string) error { return fmt.Errorf("%s: %w", what, ErrValueNotText) }

func (BrokerWords) OfSecret(_ string, err error) error { return err }

// ClientWords are the agent-secrets CLI's, whose store client words each failure itself and never
// prints the service's text: a failure as the client returned it, with no prefix of the store's; a
// missing secret printing as the client returned it and still ErrNotFound (NotFound); a value that
// is not text in the CLI's words (NotText); a listing's failure on one secret naming it
// (SecretFailure).
type ClientWords struct{}

func (ClientWords) Failed(_ string, err error) error { return err }

func (ClientWords) Missing(err error) error { return NotFound(err) }

func (ClientWords) NotText(_, requirement string) error {
	return NotText("its value is not " + requirement)
}

func (ClientWords) OfSecret(id string, err error) error { return SecretFailure{ID: id, Err: err} }
