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
)

// pi-envoy writes a roleClaimEntry for a successful claim unless the session is stopping or
// the newest record on the branch already matches the claim of the launch role. The entry data
// is {role, session_id, client_instance_id} (packages/pi-envoy/extensions/envoy.ts:3674-3692).
// This reader uses only role.
const roleClaimEntry = "envoy-role-claim"

// headBytes is the maximum number of bytes that Titles and head-only DescribeFile
// search for the title slot and header.
const headBytes = 64 << 10

// Description is what a session says about itself: its title, header and the Legion role it
// claimed.
type Description struct {
	// Title and TitleSource are the title Oh My Pi shows (its title slot's, else the header's),
	// empty when it has none.
	Title       string
	TitleSource string
	// ID, Timestamp and Cwd come from the session header.
	ID        string
	Timestamp string
	Cwd       string
	// ParentSession is the header's parentSession. The Oh My Pi release in .omp-pin sets it for
	// a new subagent transcript (task/executor.ts:4762-4767, session-manager.ts:8717-8723,5081-5087,4333-4343),
	// a fork (session-manager.ts:5672-5696,8535-8543), a branch into a new file (8242-8256),
	// and a move to a sibling file (3136-3143). A non-empty value alone does not identify a subagent.
	ParentSession string
	// RoleClaim is the role token the session's last envoy-role-claim entry names, empty when it
	// has none or that entry handed the role back.
	RoleClaim string
}

// Describe reads a session's content for its Description: the title slot and header from its first
// records, and the role claim entries from every record. A line that is not JSON is skipped, as Oh
// My Pi skips it.
func Describe(content []byte) Description {
	var d Description
	_ = describe(&d, contentLines(content), false)
	return d
}

// DescribeFile reads the session file at path for its Description, a line at a time.
// When withClaims is false, it reads at most headBytes and stops parsing after the header.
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

// contentLines returns successive lines without their terminating newline.
// It returns a final unterminated line before it returns io.EOF.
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

// readerLines returns successive lines, including any terminating newline.
// It returns a final unterminated line before it returns io.EOF.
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

// describe fills d from read, stopping after the header when headOnly.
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
	// The title slot, when the file has one, is the title: an empty one clears the header's
	// (session-loader.ts applyTitleSlot).
	if hasSlot {
		d.Title, d.TitleSource = slotTitle, slotSource
	} else {
		d.Title, d.TitleSource = headerTitle, headerSource
	}
	return nil
}

// parseTitleSlot reads the fixed-width first line Oh My Pi keeps a session's title in
// (session-title-slot.ts). It returns false for a line that is not a title slot.
func parseTitleSlot(line []byte) (title, source string, ok bool) {
	var slot struct {
		Type      string  `json:"type"`
		V         int     `json:"v"`
		Title     *string `json:"title"`
		Source    *string `json:"source"`
		UpdatedAt *string `json:"updatedAt"`
		Pad       *string `json:"pad"`
	}
	if json.Unmarshal(line, &slot) != nil || slot.Type != "title" || slot.V != 1 || slot.Title == nil || slot.UpdatedAt == nil || slot.Pad == nil {
		return "", "", false
	}
	if slot.Source != nil {
		if *slot.Source != "auto" && *slot.Source != "user" {
			return "", "", false
		}
		source = *slot.Source
	}
	return *slot.Title, source, true
}

// Titled is a session of the table with its title and header.
type Titled struct {
	Path string
	Description
}

// Titles lists every session the table holds with its title and header: the title from the row's
// title column, where Oh My Pi keeps a title it sets under SQL storage, or, when that is NULL (a
// row Import wrote), from the title slot or header of the content's head; the header from the
// content's head, read as Read reads a session, the row's content and then its parts in offset
// order, since Oh My Pi's own full write leaves the row's content empty and keeps the whole
// session in its parts (Replace). Titles does not read role claims. Describe over the session's
// whole content reads them. A database without the session tables returns no sessions.
func Titles(ctx context.Context, conn *Conn) ([]Titled, error) {
	var titled []Titled
	err := inTransaction(ctx, conn, true, func(p pinned) error {
		titled = nil // A retried try starts over (inTransaction).
		// start_offset counts bytes, so parts at or past headBytes cannot contribute to the head.
		// SQL substr counts characters for text. The buffer below keeps only the first headBytes
		// bytes across the row and its parts.
		rows, err := p.query(ctx,
			"SELECT path, title, title_source, head FROM ("+
				"SELECT path, title, title_source, 0 AS kind, 0::bigint AS start_offset, substr(content, 1, $1) AS head FROM public.omp_session_files "+
				"UNION ALL "+
				"SELECT p.path, f.title, f.title_source, 1, p.start_offset, substr(p.content, 1, $1) "+
				"FROM public.omp_session_files_parts p JOIN public.omp_session_files f ON f.path = p.path WHERE p.start_offset < $1"+
				") pieces ORDER BY path, kind, start_offset", headBytes)
		if err != nil {
			return err
		}
		defer rows.Close()
		var head bytes.Buffer
		var path string
		var title, source *string
		started := false
		finishRow := func() error {
			if !started {
				return nil
			}
			var d Description
			if err := describe(&d, contentLines(head.Bytes()), true); err != nil {
				return err
			}
			if title != nil {
				d.Title, d.TitleSource = *title, ""
				if source != nil {
					d.TitleSource = *source
				}
			}
			titled = append(titled, Titled{Path: path, Description: d})
			return nil
		}
		for rows.Next() {
			var rowPath, piece string
			var rowTitle, rowSource *string
			if err := rows.Scan(&rowPath, &rowTitle, &rowSource, &piece); err != nil {
				return err
			}
			if !started || rowPath != path {
				if err := finishRow(); err != nil {
					return err
				}
				head.Reset()
				path, title, source, started = rowPath, rowTitle, rowSource, true
			}
			if remaining := headBytes - head.Len(); remaining > 0 {
				head.WriteString(piece[:min(len(piece), remaining)])
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return finishRow()
	})
	if isUndefinedTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return titled, nil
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
	if isUndefinedTable(err) {
		return nil
	}
	return err
}
