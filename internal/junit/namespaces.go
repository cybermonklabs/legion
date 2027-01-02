package junit

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

const (
	xmlPrefix = "xml"
	xmlURI    = "http://www.w3.org/XML/1998/namespace"
	xmlns     = "xmlns"
	xmlnsURI  = "http://www.w3.org/2000/xmlns/"
	xsiURI    = "http://www.w3.org/2001/XMLSchema-instance"
)

// namespaceTokens checks lexical prefixes before xml.Token resolves them to URIs.
// Token alone leaves an undeclared prefix in the same field as a resolved URI.
type namespaceTokens struct {
	raw    *xml.Decoder
	bound  map[string]int
	scopes [][]string
}

func (r *namespaceTokens) Token() (xml.Token, error) {
	token, err := r.raw.RawToken()
	if err != nil {
		return nil, err
	}
	switch element := token.(type) {
	case xml.StartElement:
		var declarations []string
		for _, attr := range element.Attr {
			if err := qualifiedName(attr.Name); err != nil {
				return nil, err
			}
			if !namespaceDeclaration(attr.Name) {
				continue
			}
			prefix := ""
			if attr.Name.Space == xmlns {
				prefix = attr.Name.Local
			}
			if err := validBinding(prefix, attr.Value); err != nil {
				return nil, err
			}
			declarations = append(declarations, prefix)
			r.bound[prefix]++
		}
		r.scopes = append(r.scopes, declarations)
		if err := r.checkName(element.Name); err != nil {
			return nil, err
		}
		for _, attr := range element.Attr {
			if !namespaceDeclaration(attr.Name) {
				if err := r.checkPrefix(attr.Name.Space); err != nil {
					return nil, err
				}
			}
		}
	case xml.EndElement:
		if err := r.checkName(element.Name); err != nil {
			return nil, err
		}
		if len(r.scopes) == 0 {
			return nil, errors.New("the report contains an unexpected end element")
		}
		for _, prefix := range r.scopes[len(r.scopes)-1] {
			r.bound[prefix]--
			if r.bound[prefix] == 0 {
				delete(r.bound, prefix)
			}
		}
		r.scopes = r.scopes[:len(r.scopes)-1]
	}
	return token, nil
}

func (r *namespaceTokens) checkName(name xml.Name) error {
	if err := qualifiedName(name); err != nil {
		return err
	}
	return r.checkPrefix(name.Space)
}

func (r *namespaceTokens) checkPrefix(prefix string) error {
	if prefix == xmlns || prefix != "" && prefix != xmlPrefix && r.bound[prefix] == 0 {
		return fmt.Errorf("unbound XML namespace prefix %q", prefix)
	}
	return nil
}

func qualifiedName(name xml.Name) error {
	if strings.ContainsRune(name.Local, ':') {
		return fmt.Errorf("malformed XML qualified name %q", name.Local)
	}
	if name.Space == "" {
		return nil
	}
	// RawToken validates the whole XML name. Validate the local component on its
	// own as well: a digit can occur after a colon but cannot start a name.
	if _, err := xml.NewDecoder(strings.NewReader("<" + name.Local + "/>")).RawToken(); err != nil {
		return fmt.Errorf("malformed XML qualified name %s:%s", name.Space, name.Local)
	}
	return nil
}

func validBinding(prefix, uri string) error {
	switch {
	case prefix == xmlns, uri == xmlns, uri == xmlnsURI, (prefix == xmlPrefix) != (uri == xmlURI):
		return errors.New("the report binds a reserved namespace declaration name")
	case prefix != "" && uri == "":
		return fmt.Errorf("empty XML namespace binding for prefix %q", prefix)
	default:
		return nil
	}
}

func namespaceDeclaration(name xml.Name) bool {
	return name.Space == xmlns || name == (xml.Name{Local: xmlns})
}
