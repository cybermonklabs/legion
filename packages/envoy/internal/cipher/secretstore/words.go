package secretstore

import "fmt"

type Words interface {
	Failed(what string, err error) error
	Missing(err error) error
	NotText(what, requirement string) error
	OfSecret(id string, err error) error
}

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

type ClientWords struct{}

func (ClientWords) Failed(_ string, err error) error { return err }

func (ClientWords) Missing(err error) error { return NotFound(err) }

func (ClientWords) NotText(_, requirement string) error {
	return NotText("its value is not " + requirement)
}

func (ClientWords) OfSecret(id string, err error) error { return SecretFailure{ID: id, Err: err} }
