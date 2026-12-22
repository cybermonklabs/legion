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

const headBytes = 64 << 10

type Description struct {
	// Title and TitleSource are the title Oh My Pi shows (its title slot's, else the header's),
	// empty when it has none.
	Title       string
	TitleSource string
	// ID, Timestamp and Cwd come from the session header.
	ID        string
	Timestamp string
	Cwd       string
	// ParentSession is the header's parentSession. The pinned Oh My Pi sets it when it creates a
	// subagent transcript (task/executor.ts:4857-4866 and SessionManager.open). It also sets it
	// when forking (SessionManager.fork and forkFrom), branching (createBranchedSession), or
	// moving to a sibling (session-manager.ts:3892-3905). This field alone does not identify a subagent.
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
	// The title slot, when the file has one, is the title: an empty one clears the header's
	// (session-loader.ts applyTitleSlot).
	if hasSlot {
		d.Title, d.TitleSource = slotTitle, slotSource
	} else {
		d.Title, d.TitleSource = headerTitle, headerSource
	}
	return nil
}

// parseTitleSlot reads the fixed-width first line Oh My Pi keeps a session's title in, by its own
// rule (session-title-slot.ts's parseTitleSlotObject, which its loader and its store both read the
// line with): a JSON object whose type is "title", whose v is the number 1, whose title, updatedAt
// and pad are strings, and whose source, where it has one, is "auto" or "user". Each key is read
// as written, never folded to another case. It returns false for a line that is not a title slot.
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

// Listed is a session the table holds, as its row's path and title columns name it.
type Listed struct {
	Path string
	// Title and TitleSource are the row's title and title_source, where Oh My Pi keeps a title it
	// sets under SQL storage, each empty where NULL. Titled is false where title is NULL, as in a
	// row Import wrote, whose title is in its content's head (DescribeHead).
	Title, TitleSource string
	Titled             bool
}

// List lists every session the table holds, in path order, by its row's path, title and
// title_source alone, in one statement that reads no content and no part, so it costs the table's
// row count and not its sessions' size. A database without the session table holds no session.
func List(ctx context.Context, conn *Conn) ([]Listed, error) {
	var listed []Listed
	err := inTransaction(ctx, conn, true, func(p pinned) error {
		listed = nil
		rows, err := p.query(ctx, "SELECT path, title, title_source FROM public.omp_session_files ORDER BY path")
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

// DescribeHead reads the session the table holds at path for its title slot and header, as
// DescribeFile reads a file's head: its first headBytes bytes, read as Read reads the whole of it
// (readHead), and no role claim. ok is false when the table holds no row at path; a database
// without the session tables holds none.
func DescribeHead(ctx context.Context, conn *Conn, path string) (d Description, ok bool, err error) {
	var head []byte
	err = inTransaction(ctx, conn, true, func(p pinned) error {
		head, ok = nil, false
		if err := p.queryRow(ctx, "SELECT EXISTS (SELECT FROM public.omp_session_files WHERE path = $1)", path).Scan(&ok); err != nil || !ok {
			return err
		}
		first, err := readHead(ctx, p, path)
		head = first
		return err
	})
	if tableMissing(err) {
		return Description{}, false, nil
	}
	if err != nil {
		return Description{}, false, fmt.Errorf("read the head of session %s: %w", path, err)
	}
	if ok {
		_ = describe(&d, contentLines(head), true)
	}
	return d, ok, nil
}

// headerID is the session id the session header at the start of head names, by the rule Oh My
// Pi's store keeps its id table by (sessionHeaderIdInPrefix, session-storage.ts): the first line,
// or the line after it where the first is a title slot (parseTitleSlot), whole up to its newline,
// parsed as JSON, an object whose type is "session" and whose id is a string. Each key is read as
// written. ok is false where head holds no such line: no newline ends it, it is no JSON object, or
// it is another record.
func headerID(head []byte) (id string, ok bool) {
	if first, rest, cut := bytes.Cut(head, []byte("\n")); cut {
		if _, _, slot := parseTitleSlot(first); slot {
			head = rest
		}
	}
	line, _, cut := bytes.Cut(head, []byte("\n"))
	if !cut {
		return "", false
	}
	var header map[string]json.RawMessage
	if json.Unmarshal(line, &header) != nil {
		return "", false
	}
	if kind, isString := jsonString(header["type"]); !isString || kind != "session" {
		return "", false
	}
	return jsonString(header["id"])
}

// jsonString is the string raw holds where raw is a JSON string, and false for any other value,
// null among them, or none.
func jsonString(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}
