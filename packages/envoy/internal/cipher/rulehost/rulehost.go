package rulehost

import (
	"net"
	"net/netip"
	"strings"

	"golang.org/x/net/idna"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/netaddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/weborigin"
)

const (
	maxName  = 253
	maxLabel = 63
)

const (
	noDNSName      = "is no DNS name: a host is labels of letters, digits and hyphens between single dots, none empty and none opening or closing with a hyphen, after an optional leading wildcard label, so the airlock binds it nowhere"
	writeAHostName = "write a host name of letters, digits and hyphens between single dots, with at most one leading \"*.\""
)

func Refusal(h string) string {
	text, _ := refusal(h)
	return text
}

func refusal(h string) (text, form string) {
	if strings.Contains(h, "://") {
		return "holds a scheme, and a host is a name alone, so it binds nothing; write the service's host name with no scheme, path or port", ""
	}
	if addr, ok := ipLiteral(h); ok {
		return ipHostRefusal(h, addr)
	}
	reason := why(h)
	if reason == "" {
		return "", ""
	}
	if form := canonicalForm(h); form != "" {
		return reason + "; write it as " + form, form
	}
	return reason + "; " + writeAHostName, ""
}

func why(h string) string {
	if proxyrules.HostShapeOK(h) {
		return beyondShape(fold.ASCII(h))
	}
	if reason := shapeReason(fold.ASCII(h)); reason != "" {
		return reason
	}
	return noDNSName
}

func shapeReason(h string) string {
	switch {
	case h == "":
		return "is empty, so it names no host and binds nothing"
	case !isASCII(h):
		return "is not ASCII, and a client sends an internationalized name as its punycode, so no request names this spelling and the host binds nothing"
	case strings.HasSuffix(h, "."):
		return dotReason(h)
	}
	if _, port, err := net.SplitHostPort(h); err == nil && port != "" && strings.Trim(port, "0123456789") == "" {
		return "holds a port, and the proxy compares a CONNECT's host without its port, so the host binds nothing"
	}
	name, wildcard := strings.CutPrefix(h, "*.")
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if reason := labelReason(label); reason != "" {
			return reason
		}
	}
	if last := labels[len(labels)-1]; strings.Trim(last, "0123456789") == "" {
		return numberReason(wildcard)
	}
	return ""
}

func labelReason(label string) string {
	if label == "" {
		return "has an empty label, from a leading or doubled dot, so no request names it and the host binds nothing"
	}
	for i := range len(label) {
		switch c := label[i]; {
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-':
		case c == '*':
			return "has a * other than one leading \"*.\", the only wildcard airlock.HostBound reads, so the host binds nothing"
		case c == '[' || c == ']':
			return "holds a bracket, which the proxy takes off a request's host, so no request names it and the host binds nothing"
		case c == '%':
			return "holds a %, which no host name holds, so the host binds nothing"
		case c <= ' ' || c == 0x7f:
			return "holds white space or a control character, which no host name holds, so the host binds nothing"
		case c == '_':
			return "holds an underscore, which is outside the LDH grammar public host names are written in: it binds when DNS answers for it, but it is no host in the one spelling a rules host is written in"
		case c == ':':
			return noDNSName
		default:
			return "holds a character other than a letter, a digit, a hyphen and a dot, which no host name holds, so the host binds nothing"
		}
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return "has a label that starts or ends with a hyphen, which a host name does not have"
	}
	return ""
}

func beyondShape(h string) string {
	if len(h) > maxName {
		return "is longer than 253 characters, the longest name DNS carries, so the host binds nothing"
	}
	name, wildcard := strings.CutPrefix(h, "*.")
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if len(label) > maxLabel {
			return "has a label longer than 63 characters, the longest DNS carries, so the host binds nothing"
		}
		if err := weborigin.ReservedLabel(label); err != nil {
			if strings.HasPrefix(label, "xn--") {
				return "has an xn-- label the IDNA lookup profile refuses, a Fake A-label (RFC 5890 section 2.3.1) that is the punycode of no internationalized name, so it is no host in the one spelling a rules host is written in"
			}
			return "has a label with \"--\" as its third and fourth characters, a reserved form (RFC 5890 section 2.3.1) public certificate authorities refuse to issue for, so it is no host in the one spelling a rules host is written in"
		}
	}
	if weborigin.NumericLabel(labels[len(labels)-1]) {
		return numberReason(wildcard)
	}
	return ""
}

func numberReason(wildcard bool) string {
	if wildcard {
		return "is a wildcard whose last label is a number, which no host name has, so airlock.HostBound would match it against addresses by their text"
	}
	return "ends in a number, which no host name does: the WHATWG URL parser reads a host whose last label is a number as an IPv4 address - in a form netip does not read when it has a leading zero, fewer than four parts or a hex part - or refuses it as no host, and clients read such a host differently, so it is no host in the one spelling a rules host is written in"
}

func dotReason(h string) string {
	const noName = "ends in a dot, and without it is no host name either, so no request is bound to it and the host binds nothing"
	const decrypted = "ends in a dot, which a client drops from the TLS server name it sends, so the proxy decrypts a CONNECT to it and airlock.Decide refuses every request it carries (\"sni mismatch\"): the entry carries no secret there"
	name := strings.TrimRight(h, ".")
	if len(h)-len(name) > 1 || !resolverReads(name) {
		return noName
	}
	if rest := why(name); rest != "" {
		return decrypted + ", and without the dot it " + rest
	}
	return decrypted
}

func resolverReads(name string) bool {
	if suffix, ok := strings.CutPrefix(name, "*."); ok {
		name = "a." + suffix
	}
	if name == "" || len(name) > maxName {
		return false
	}
	nonNumeric := false
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > maxLabel || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			switch c := label[i]; {
			case 'a' <= c && c <= 'z', c == '_', c == '-':
				nonNumeric = true
			case '0' <= c && c <= '9':
			default:
				return false
			}
		}
	}
	return nonNumeric
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func ipLiteral(h string) (netip.Addr, bool) {
	s := h
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"), "."))
	return addr, err == nil
}

func ipHostRefusal(h string, addr netip.Addr) (text, form string) {
	const rename = "; name the service by its host name"
	canonical := netaddr.Canonical(addr).String()
	written := "is an IP address, and "
	if canonical != h {
		written, form = "is an IP address, "+canonical+" in its canonical form, and ", canonical
	}
	switch {
	case fold.ASCII(h) == canonical:
		return written + "a client sends no TLS server name for an address, so the proxy decrypts a CONNECT to it and airlock.Decide refuses every request it carries (\"sni mismatch\"): the entry carries no secret there" + rename, form
	case strings.HasSuffix(strings.TrimSuffix(h, "]"), "."):
		return written + "with a trailing dot it is a name of numbers alone, which the resolver refuses, so a CONNECT to it is refused before anything is bound: the entry carries no secret there" + rename, form
	}
	return written + "this spelling is no CONNECT's host, since the proxy reads the address a CONNECT names in its canonical form, so it binds nothing and a CONNECT to the address is tunnelled unread: the entry carries no secret there" + rename, form
}

func canonicalForm(h string) string {
	prefix, name := "", h
	if rest, ok := strings.CutPrefix(h, "*."); ok {
		prefix, name = "*.", rest
	}
	if !isASCII(name) {
		ascii, err := idna.Lookup.ToASCII(name)
		if err != nil {
			return ""
		}
		name = ascii
	}
	form := prefix + strings.TrimSuffix(fold.ASCII(name), ".")
	if why(form) != "" {
		return ""
	}
	return form
}
