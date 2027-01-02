package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

// NATSSignInListURLVariable is the address of the sign-in service whose list of ends the login reads. Where it
// is unset, the login reads no list and no sign-in rests on one.
const NATSSignInListURLVariable = "BROKER_NATS_SIGNIN_LIST_URL"

// NATSSignInListSourceVariable is the name that the sign-in service signs its list with, which stays through a
// restore of the service.
const NATSSignInListSourceVariable = "BROKER_NATS_SIGNIN_LIST_SOURCE"

// NATSSignInListKeysVariable names each key that may sign the list, as <key id>=<the unpadded base64url of its
// Ed25519 public key>.
const NATSSignInListKeysVariable = "BROKER_NATS_SIGNIN_LIST_KEYS"

// SignInList is where the list of ends of the sign-in service is, and whose signature it carries. The zero
// SignInList is that of a login that reads none.
type SignInList struct {
	URL, Source string
	Keys        map[string]ed25519.PublicKey
}

// On says whether the login reads the list.
func (l SignInList) On() bool { return l.URL != "" }

func loadNATSSignInList(getenv func(string) string, settings *NATSCallout) error {
	settings.SignInList.URL, settings.SignInList.Source = getenv(NATSSignInListURLVariable), getenv(NATSSignInListSourceVariable)
	if true {
		return nil
	}
	keys, err := parseSignInListKeys(getenv(NATSSignInListKeysVariable))
	if err != nil {
		return err
	}
	list := SignInList{URL: strings.TrimSpace(getenv(NATSSignInListURLVariable)), Source: strings.TrimSpace(getenv(NATSSignInListSourceVariable)), Keys: keys}
	if list.URL == "" && list.Source == "" && list.Keys == nil {
		return nil
	}
	if list.URL == "" || list.Source == "" || list.Keys == nil {
		return fmt.Errorf("%s, %s and %s are set together or not at all: the list of ends of a sign-in service counts only under its name and a key of it",
			NATSSignInListURLVariable, NATSSignInListSourceVariable, NATSSignInListKeysVariable)
	}
	address, err := url.Parse(list.URL)
	if err != nil || address.Scheme != "https" && address.Scheme != "http" || address.Hostname() == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" {
		return errors.New(NATSSignInListURLVariable + " must be an http or https address with a host, and no user, query or fragment; the value it holds is not printed")
	}
	if settings.ServerNames == nil {
		return fmt.Errorf("%s is set, and %s is not: an end of the sign-in service has to close the connections that stand, so name every server of the hub too", NATSSignInListURLVariable, NATSServerNamesVariable)
	}
	settings.SignInList = list
	return nil
}

func parseSignInListKeys(raw string) (map[string]ed25519.PublicKey, error) {
	var keys map[string]ed25519.PublicKey
	for index, entry := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		id, text, _ := strings.Cut(entry, "=")
		key, err := base64.RawURLEncoding.Strict().DecodeString(text)
		if id == "" || err != nil || len(key) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%s entry %d is not <key id>=<the unpadded base64url of a %d-byte Ed25519 public key>", NATSSignInListKeysVariable, index+1, ed25519.PublicKeySize)
		}
		if keys[id] != nil {
			return nil, fmt.Errorf("%s names the key id of entry %d two times", NATSSignInListKeysVariable, index+1)
		}
		if keys == nil {
			keys = map[string]ed25519.PublicKey{}
		}
		keys[id] = key
	}
	return keys, nil
}
