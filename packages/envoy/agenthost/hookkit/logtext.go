package hookkit

import (
	"regexp"
	"strings"
)

// URLNotPrinted is what a text says in place of a URL that is not plain.
const URLNotPrinted = "(not printed: it carries a credential or is not a plain http(s) URL)"

var (
	cleanScheme = regexp.MustCompile(`^(?i)(https?)://`)
	cleanPath   = regexp.MustCompile(`^[A-Za-z0-9._~/-]*$`)
	cleanIPv6   = regexp.MustCompile(`^[0-9A-Fa-f:.]+$`)
	cleanPort   = regexp.MustCompile(`^[0-9]{1,5}$`)
	dnsLabel    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// IsCleanURL is isCleanUrl(raw): a plain http(s) URL with no user info, query, fragment, '%' or '\',
// whose host is a DNS name or a bracketed IPv6 address.
func IsCleanURL(raw string) bool {
	for _, r := range raw {
		if r <= 0x20 || r >= 0x7f || strings.ContainsRune(`@%?#\`, r) {
			return false
		}
	}
	scheme := cleanScheme.FindString(raw)
	if scheme == "" || !CanParseURL(raw) {
		return false
	}
	rest := raw[len(scheme):]
	hostPort, path := rest, ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		hostPort, path = rest[:slash], rest[slash:]
	}
	return cleanHostPort(hostPort) && cleanPath.MatchString(path)
}

func cleanHostPort(hostPort string) bool {
	host := hostPort
	port, hasPort := "", false
	if strings.HasPrefix(hostPort, "[") {
		end := strings.IndexByte(hostPort, ']')
		if end < 0 {
			return false
		}
		host = hostPort[1:end]
		if after := hostPort[end+1:]; after != "" {
			if !strings.HasPrefix(after, ":") {
				return false
			}
			port, hasPort = after[1:], true
		}
		if !cleanIPv6.MatchString(host) || !CanParseURL("http://["+host+"]") {
			return false
		}
	} else {
		if colon := strings.IndexByte(hostPort, ':'); colon >= 0 {
			host, port, hasPort = hostPort[:colon], hostPort[colon+1:], true
		}
		if !isDNSName(host) {
			return false
		}
	}
	return !hasPort || cleanPort.MatchString(port)
}

func isDNSName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// URLForText is urlForText(url, setting): url when it is plain, else the setting's name and
// URLNotPrinted.
func URLForText(url, setting string) string {
	if IsCleanURL(url) {
		return url
	}
	return setting + " " + URLNotPrinted
}

// RequestForText is requestForText(base, requestURL, setting): the request's URL when base is plain
// and the request URL starts with it, else the setting's name and URLNotPrinted.
func RequestForText(base, requestURL, setting string) string {
	hidden := setting + " " + URLNotPrinted
	if !IsCleanURL(base) {
		return hidden
	}
	baseUnits := UTF16(base)
	requestUnits := UTF16(requestURL)
	cut := len(baseUnits)
	if cut > len(requestUnits) {
		cut = len(requestUnits)
	}
	head := FromUTF16(requestUnits[:cut])
	rest := FromUTF16(requestUnits[cut:])
	follows := rest == "" || strings.HasSuffix(base, "/") || strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "?")
	if strings.ToLower(head) != strings.ToLower(base) || !follows {
		return hidden
	}
	return base + rest
}
