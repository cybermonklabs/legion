package omp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const blobPrefix = "blob:sha256:"

var imageBlobHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

// The loader restores blobs before the context is built, including blobs in
// native payloads and entry patches. The request later omits unreadable inline
// image blocks, including blocks whose references could not be resolved.
type sessionBlobs struct {
	read  func(string) ([]byte, error)
	cache map[blobSite]string
}

type blobSite struct {
	ref string
	url bool
}

// Never send a noncanonical reference to the caller's store, where the hash
// may become a file name.
func (b *sessionBlobs) resolve(data string, asURL bool) (string, error) {
	hash, ok := strings.CutPrefix(data, blobPrefix)
	if !ok || !imageBlobHash.MatchString(hash) {
		return data, nil
	}
	site := blobSite{data, asURL}
	if cached, ok := b.cache[site]; ok {
		return cached, nil
	}
	body, err := b.read(hash)
	if err != nil {
		return "", fmt.Errorf("resolve session image %s: %w", hash, err)
	}
	if body != nil {
		if asURL {
			data = strings.ToValidUTF8(string(body), "\uFFFD")
		} else {
			data = base64.StdEncoding.EncodeToString(body)
		}
	}
	if b.cache == nil {
		b.cache = make(map[blobSite]string)
	}
	b.cache[site] = data
	return data, nil
}

func (b *sessionBlobs) restoreEntry(line []byte) ([]byte, error) {
	if b.read == nil || (!bytes.Contains(line, []byte(blobPrefix)) && !bytes.Contains(line, []byte(`\u00`))) {
		return line, nil
	}
	scan := blobScan{line: line, decoder: json.NewDecoder(bytes.NewReader(line))}
	scan.decoder.UseNumber()
	if _, err := scan.value(""); err != nil {
		return nil, err
	}
	slices.SortFunc(scan.sites, func(a, b blobSpan) int { return a.start - b.start })
	var restored []byte
	at := 0
	for _, site := range scan.sites {
		if site.end == 0 { // Shadowed by a duplicate key.
			continue
		}
		value, err := b.resolve(site.ref, site.url)
		if err != nil {
			return nil, err
		}
		if value == site.ref {
			continue
		}
		restored = append(restored, line[at:site.start]...)
		quoted, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		restored = append(restored, quoted...)
		at = site.end
	}
	if at == 0 {
		return line, nil
	}
	return append(restored, line[at:]...), nil
}

// blobScan follows resolvedImageSiteOf and blobRefSitesIn. Array elements
// inherit their holder's key. Snapcompact frames are not resolved by this pass.
// Only the string tokens at the collected byte ranges may change.
type blobScan struct {
	line    []byte
	decoder *json.Decoder
	sites   []blobSpan
}

type blobSpan struct {
	start, end int
	ref        string
	url        bool
}

func (s *blobScan) value(key string) (blobSpan, error) {
	before := int(s.decoder.InputOffset())
	token, err := s.decoder.Token()
	if err != nil {
		return blobSpan{}, err
	}
	switch node := token.(type) {
	case string:
		start := before + bytes.IndexByte(s.line[before:s.decoder.InputOffset()], '"')
		site := blobSpan{start: start, end: int(s.decoder.InputOffset()), ref: node, url: key == "image_url"}
		if site.url && strings.HasPrefix(node, blobPrefix) {
			s.sites = append(s.sites, site)
		}
		return site, nil
	case json.Delim:
		switch node {
		case '{':
			if err := s.object(key); err != nil {
				return blobSpan{}, err
			}
		case '[':
			for s.decoder.More() {
				if _, err := s.value(key); err != nil {
					return blobSpan{}, err
				}
			}
		}
		_, err := s.decoder.Token() // Closing delimiter.
		return blobSpan{}, err
	}
	return blobSpan{}, nil
}

func (s *blobScan) object(key string) error {
	var kind, mime string
	var data, result blobSpan
	// Like JSON.parse, only the last occurrence of a property is visible.
	start := len(s.sites)
	var childSites map[string][2]int
	for s.decoder.More() {
		name, err := s.decoder.Token()
		if err != nil {
			return err
		}
		childKey := name.(string)
		if old, ok := childSites[childKey]; ok {
			for i := old[0]; i < old[1]; i++ {
				s.sites[i].end = 0
			}
			delete(childSites, childKey)
		}
		childStart := len(s.sites)
		span, err := s.value(childKey)
		if err != nil {
			return err
		}
		if childEnd := len(s.sites); childEnd > childStart {
			if childSites == nil {
				childSites = make(map[string][2]int)
			}
			childSites[childKey] = [2]int{childStart, childEnd}
		}
		switch childKey {
		case "type":
			kind = span.ref
		case "mimeType":
			mime = span.ref
		case "data":
			data = span
		case "result":
			result = span
		}
	}
	switch {
	case data.end != 0 && (key == "content" && kind == "image" ||
		key == "images" && (kind == "image" || strings.HasPrefix(strings.ToLower(mime), "image/"))):
		if strings.HasPrefix(data.ref, blobPrefix) {
			s.sites = append(s.sites[:start], data)
		}
	case kind == "image_generation_call":
		if strings.HasPrefix(result.ref, blobPrefix) {
			s.sites = append(s.sites, result)
		}
	}
	return nil
}
