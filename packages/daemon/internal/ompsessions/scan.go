package ompsessions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const roleClaimEntry = "envoy-role-claim"

const headBytes = 64 << 10

type Description struct {
	Title         string
	TitleSource   string
	ID            string
	Timestamp     string
	Cwd           string
	ParentSession string
	RoleClaim     string
}

func Describe(content []byte) Description {
	var d Description
	_ = describe(&d, contentLines(content), false)
	return d
}

func DescribeFile(path string, withClaims bool) (Description, error) {
	file, err := os.Open(path)
	if err != nil {
		return Description{}, err
	}
	defer file.Close()
	var reader io.Reader = file
	if !withClaims {
		reader = io.LimitReader(file, headBytes)
	}
	var d Description
	if err := describe(&d, readerLines(reader), !withClaims); err != nil {
		return Description{}, fmt.Errorf("read session %s: %w", path, err)
	}
	return d, nil
}

func contentLines(content []byte) func() ([]byte, error) {
	return func() ([]byte, error) {
		if len(content) == 0 {
			return nil, io.EOF
		}
		line := content
		if i := bytes.IndexByte(content, '\n'); i >= 0 {
			line, content = content[:i], content[i+1:]
		} else {
			content = nil
		}
		return line, nil
	}
}

func readerLines(r io.Reader) func() ([]byte, error) {
	reader := bufio.NewReaderSize(r, 64<<10)
	return func() ([]byte, error) {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 && errors.Is(err, io.EOF) {
			err = nil
		}
		return line, err
	}
}

func describe(d *Description, read func() ([]byte, error), headOnly bool) error {
	first, sawHeader := true, false
	var headerTitle, headerSource string
	var slotTitle, slotSource string
	var hasSlot bool
	for {
		line, err := read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if !sawHeader {
			line = bytes.TrimSpace(line)
			wasFirst := first
			first = false
			if !json.Valid(line) {
				continue
			}
			if wasFirst {
				slotTitle, slotSource, hasSlot = parseTitleSlot(line)
				if hasSlot {
					continue
				}
			}
			sawHeader = true
			var header struct {
				Type          string `json:"type"`
				ID            string `json:"id"`
				Title         string `json:"title"`
				TitleSource   string `json:"titleSource"`
				Timestamp     string `json:"timestamp"`
				Cwd           string `json:"cwd"`
				ParentSession string `json:"parentSession"`
			}
			if json.Unmarshal(line, &header) == nil && header.Type == "session" {
				d.ID, d.Timestamp, d.Cwd, d.ParentSession = header.ID, header.Timestamp, header.Cwd, header.ParentSession
				headerTitle, headerSource = header.Title, header.TitleSource
			}
			if headOnly {
				break
			}
			continue
		}
		if !bytes.Contains(line, []byte(roleClaimEntry)) {
			continue
		}
		var custom struct {
			Type       string `json:"type"`
			CustomType string `json:"customType"`
			Data       struct {
				Role *string `json:"role"`
			} `json:"data"`
		}
		if json.Unmarshal(bytes.TrimSpace(line), &custom) != nil || custom.Type != "custom" || custom.CustomType != roleClaimEntry {
			continue
		}
		d.RoleClaim = ""
		if custom.Data.Role != nil {
			d.RoleClaim = *custom.Data.Role
		}
	}
	if hasSlot {
		d.Title, d.TitleSource = slotTitle, slotSource
	} else {
		d.Title, d.TitleSource = headerTitle, headerSource
	}
	return nil
}

func parseTitleSlot(line []byte) (title, source string, ok bool) {
	var slot map[string]json.RawMessage
	if json.Unmarshal(line, &slot) != nil {
		return "", "", false
	}
	var v float64
	kind, isTitle := jsonString(slot["type"])
	if !isTitle || kind != "title" || len(slot["v"]) == 0 || json.Unmarshal(slot["v"], &v) != nil || v != 1 {
		return "", "", false
	}
	title, hasTitle := jsonString(slot["title"])
	_, hasUpdatedAt := jsonString(slot["updatedAt"])
	_, hasPad := jsonString(slot["pad"])
	if !hasTitle || !hasUpdatedAt || !hasPad {
		return "", "", false
	}
	if raw, named := slot["source"]; named {
		if source, ok = jsonString(raw); !ok || (source != "auto" && source != "user") {
			return "", "", false
		}
	}
	return title, source, true
}

type Listed struct {
	Path               string
	Title, TitleSource string
	Titled             bool
}

func List(ctx context.Context, conn *Conn) ([]Listed, error) {
	var listed []Listed
	err := inTransaction(ctx, conn, true, func(p pinned) error {
		listed = nil
		rows, err := p.query(ctx, "SELECT path, title, title_source FROM public.omp_session_files WHERE path NOT LIKE $1 ORDER BY path", KeeperMetadataPrefix+"%")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var session Listed
			var title, source *string
			if err := rows.Scan(&session.Path, &title, &source); err != nil {
				return err
			}
			if title != nil {
				session.Title, session.Titled = *title, true
			}
			if source != nil {
				session.TitleSource = *source
			}
			listed = append(listed, session)
		}
		return rows.Err()
	})
	if tableMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return listed, nil
}

func DescribeHead(ctx context.Context, conn *Conn, path string) (d Description, ok bool, err error) {
	var head []byte
	err = inTransaction(ctx, conn, true, func(p pinned) error {
		head, ok = nil, false
		there, err := tablesThere(ctx, p)
		if err != nil || !there.files {
			return err
		}
		if err := p.queryRow(ctx, "SELECT EXISTS (SELECT FROM public.omp_session_files WHERE path = $1)", path).Scan(&ok); err != nil || !ok {
			return err
		}
		head, err = readHead(ctx, p, path, headBytes, there.parts)
		return err
	})
	if err != nil {
		return Description{}, false, fmt.Errorf("read the head of session %s: %w", path, err)
	}
	if ok {
		_ = describe(&d, contentLines(head), true)
	}
	return d, ok, nil
}

func headerLine(head []byte) (line []byte, complete bool) {
	first, rest, cut := bytes.Cut(head, []byte("\n"))
	if !cut {
		return nil, false
	}
	if _, _, slot := parseTitleSlot(first); !slot {
		return first, true
	}
	line, _, complete = bytes.Cut(rest, []byte("\n"))
	return line, complete
}

var surrogatesInPairs = regexp.MustCompile(`^"(?s:[^\\]|\\[^u]|\\u(?:[^dD]...|[dD][0-7]..)|\\u[dD][89abAB]..\\u[dD][c-fC-F]..)*"$`)

func headerID(head []byte) (id string, ok bool) {
	line, complete := headerLine(head)
	if !complete {
		return "", false
	}
	var header map[string]json.RawMessage
	if json.Unmarshal(line, &header) != nil {
		return "", false
	}
	if kind, isString := jsonString(header["type"]); !isString || kind != "session" {
		return "", false
	}
	named, isString := jsonString(header["id"])
	if !isString || !surrogatesInPairs.Match(header["id"]) {
		return "", false
	}
	return rowKey(named)
}

const maxRowKeyUnits = 255

func rowKey(id string) (key string, ok bool) {
	units := 0
	for _, r := range id {
		units += utf16.RuneLen(r)
	}
	if id == "" || units > maxRowKeyUnits || strings.Contains(id, "\x00") || !utf8.ValidString(id) {
		return "", false
	}
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, id), true
}

func jsonString(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// Probe checks that the session tables are readable without loading session content.
// A database without the session tables is valid because Oh My Pi can create them later.
func Probe(ctx context.Context, conn *Conn) error {
	err := inTransaction(ctx, conn, true, func(p pinned) error {
		if _, err := p.exec(ctx, "SELECT path, title, title_source, content FROM public.omp_session_files LIMIT 0"); err != nil {
			return err
		}
		_, err := p.exec(ctx, "SELECT path, start_offset, content FROM public.omp_session_files_parts LIMIT 0")
		return err
	})
	if tableMissing(err) {
		return nil
	}
	return err
}
