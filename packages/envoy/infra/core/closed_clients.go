package core

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats-server/v2/conf"
)

type RenderedHubConfigError struct {
	Value string
}

func (e *RenderedHubConfigError) Error() string {
	return "generated hub configuration: max_closed_clients " + e.Value + "; require 10000"
}

// RenderedHubConfigRefusal checks generated text without giving the NATS parser access to files
// or process credentials. The chart's one generated include and environment references have
// validation-only local bindings; the original configuration is never changed.
func RenderedHubConfigRefusal(text string, includes map[string]string) error {
	unreadable := &RenderedHubConfigError{Value: "is unreadable"}
	prepared, err := prepareHubConfig(text, includes, false)
	if err != nil {
		return unreadable
	}
	parsed, err := conf.ParseWithChecks(prepared)
	if err != nil {
		return unreadable
	}
	var keys []string
	for name := range parsed {
		if strings.EqualFold(name, "max_closed_clients") {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	for _, name := range keys {
		limit, ok := plain(parsed[name]).(int64)
		if !ok {
			return unreadable
		}
		if limit != 10000 {
			return &RenderedHubConfigError{Value: strconv.FormatInt(limit, 10)}
		}
	}
	return nil
}

type hubConfigParser struct {
	text     string
	at       int
	out      strings.Builder
	includes map[string]string
}

func prepareHubConfig(text string, includes map[string]string, inline bool) (string, error) {
	p := hubConfigParser{text: text, includes: includes}
	p.space()
	wrapped := p.at < len(text) && text[p.at] == '{'
	if wrapped {
		if inline {
			p.at++
		} else {
			p.copy(1)
		}
	}
	if err := p.fields(nil, wrapped, inline); err != nil {
		return "", err
	}
	p.space()
	if p.at != len(text) {
		return "", fmt.Errorf("trailing configuration")
	}
	return p.out.String(), nil
}

func (p *hubConfigParser) copy(n int) {
	p.out.WriteString(p.text[p.at : p.at+n])
	p.at += n
}

func (p *hubConfigParser) space() {
	for p.at < len(p.text) {
		r, n := utf8.DecodeRuneInString(p.text[p.at:])
		if unicode.IsSpace(r) {
			p.copy(n)
			continue
		}
		if r == '#' || strings.HasPrefix(p.text[p.at:], "//") {
			end := strings.IndexByte(p.text[p.at:], '\n')
			if end < 0 {
				end = len(p.text) - p.at
			}
			p.copy(end)
			continue
		}
		break
	}
}

func (p *hubConfigParser) fields(path []string, closing, dropClosing bool) error {
	for {
		p.space()
		if p.at == len(p.text) {
			if closing {
				return fmt.Errorf("unclosed map")
			}
			return nil
		}
		if p.text[p.at] == '}' {
			if !closing {
				return fmt.Errorf("unexpected map end")
			}
			if dropClosing {
				p.at++
			} else {
				p.copy(1)
			}
			return nil
		}
		if p.text[p.at] == ',' || p.text[p.at] == ';' {
			p.copy(1)
			continue
		}
		start := p.at
		key, quoted, err := p.key()
		if err != nil {
			return err
		}
		end := p.at
		if !quoted && strings.EqualFold(key, "include") && end < len(p.text) {
			r, _ := utf8.DecodeRuneInString(p.text[end:])
			if unicode.IsSpace(r) {
				if len(path) != 0 {
					return fmt.Errorf("nested include")
				}
				if err := p.include(); err != nil {
					return err
				}
				continue
			}
		}
		p.out.WriteString(p.text[start:end])
		p.space()
		if p.at < len(p.text) && (p.text[p.at] == ':' || p.text[p.at] == '=') {
			p.copy(1)
			p.space()
		}
		child := append(path[:len(path):len(path)], strings.ToLower(key))
		if err := p.value(child); err != nil {
			return err
		}
	}
}

func (p *hubConfigParser) key() (string, bool, error) {
	if p.text[p.at] == '\'' || p.text[p.at] == '"' {
		quote := p.text[p.at]
		p.at++
		start := p.at
		for p.at < len(p.text) && p.text[p.at] != quote {
			p.at++
		}
		if p.at == len(p.text) {
			return "", false, fmt.Errorf("unclosed key")
		}
		key := p.text[start:p.at]
		p.at++
		return key, true, nil
	}
	start := p.at
	for p.at < len(p.text) {
		r, n := utf8.DecodeRuneInString(p.text[p.at:])
		if unicode.IsSpace(r) || r == ':' || r == '=' {
			break
		}
		if strings.ContainsRune("{}[],;'\"", r) {
			return "", false, fmt.Errorf("unsupported key")
		}
		p.at += n
	}
	if p.at == start {
		return "", false, fmt.Errorf("missing key")
	}
	return p.text[start:p.at], false, nil
}

func (p *hubConfigParser) include() error {
	for p.at < len(p.text) && (p.text[p.at] == ' ' || p.text[p.at] == '\t') {
		p.at++
	}
	if p.at == len(p.text) {
		return fmt.Errorf("missing include")
	}
	var target string
	if p.text[p.at] == '\'' || p.text[p.at] == '"' {
		quote := p.text[p.at]
		p.at++
		start := p.at
		for p.at < len(p.text) && p.text[p.at] != quote {
			p.at++
		}
		if p.at == len(p.text) {
			return fmt.Errorf("unclosed include")
		}
		target = p.text[start:p.at]
		p.at++
	} else {
		start := p.at
		for p.at < len(p.text) && !strings.ContainsRune(";\r\n \t}", rune(p.text[p.at])) {
			p.at++
		}
		target = p.text[start:p.at]
	}
	for p.at < len(p.text) && (p.text[p.at] == ' ' || p.text[p.at] == '\t') {
		p.at++
	}
	if p.at < len(p.text) && p.text[p.at] == ';' {
		p.at++
	}
	if target != "auth.conf" {
		return fmt.Errorf("unsupported include")
	}
	text, ok := p.includes["auth.conf"]
	if !ok {
		return fmt.Errorf("missing include")
	}
	prepared, err := prepareHubConfig(text, nil, true)
	if err != nil {
		return err
	}
	p.out.WriteByte('\n')
	p.out.WriteString(prepared)
	p.out.WriteByte('\n')
	return nil
}

func (p *hubConfigParser) value(path []string) error {
	if p.at == len(p.text) {
		return fmt.Errorf("missing value")
	}
	switch p.text[p.at] {
	case '{':
		p.copy(1)
		return p.fields(path, true, false)
	case '[':
		p.copy(1)
		for {
			p.space()
			if p.at == len(p.text) {
				return fmt.Errorf("unclosed array")
			}
			if p.text[p.at] == ']' {
				p.copy(1)
				return nil
			}
			if p.text[p.at] == ',' {
				p.copy(1)
				continue
			}
			child := append(path[:len(path):len(path)], "[]")
			if err := p.value(child); err != nil {
				return err
			}
		}
	case '\'', '"':
		quote := p.text[p.at]
		p.copy(1)
		for p.at < len(p.text) {
			c := p.text[p.at]
			p.copy(1)
			if c == quote {
				return nil
			}
			if c == '\\' && quote == '"' {
				if p.at == len(p.text) {
					return fmt.Errorf("unclosed string")
				}
				p.copy(1)
			}
		}
		return fmt.Errorf("unclosed string")
	case '(', '}', ']', ',', ';':
		return fmt.Errorf("unsupported value")
	}
	start := p.at
	for p.at < len(p.text) {
		r, n := utf8.DecodeRuneInString(p.text[p.at:])
		if unicode.IsSpace(r) || strings.ContainsRune(";,]}", r) {
			break
		}
		if r == '\\' || r == '\'' {
			return fmt.Errorf("unsupported raw string")
		}
		p.at += n
	}
	if p.at == start {
		return fmt.Errorf("missing value")
	}
	value := p.text[start:p.at]
	if !strings.HasPrefix(value, "$") {
		p.out.WriteString(value)
		return nil
	}
	binding := ""
	switch strings.Join(path, ".") {
	case "server_name":
		if value == "$SERVER_NAME" {
			binding = `"validation-hub"`
		}
	case "cluster.routes":
		if value == "$NATS_ROUTE_URLS" {
			binding = `["nats://route:x@validation-hub:6222"]`
		}
	case "cluster.authorization.password":
		if value == "$NATS_ROUTE_PASSWORD" {
			binding = `"validation-password"`
		}
	}
	if binding == "" {
		return fmt.Errorf("unsupported variable")
	}
	p.out.WriteString(binding)
	return nil
}
