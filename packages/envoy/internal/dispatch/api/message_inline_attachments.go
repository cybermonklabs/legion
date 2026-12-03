package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	inlineAttachmentRawLimit = 192 << 10
	// Bound the two JSON strings inside the 1 MiB NATS envelope. Leave room for
	// the other envelope fields, including the subject, summary and headers.
	inlineAttachmentEscapedLimit = (1 << 20) - (16 << 10)
	// One preparation (including the metadata read) cannot run out the attempt's claim.
	inlineAttachmentReadLimit = 2 * time.Second

	inlineAttachmentTooLarge    = "Too large to carry in this delivery."
	inlineAttachmentUnreadable  = "This file could not be read."
	inlineAttachmentUnavailable = "This file version could not be found."
	inlineAttachmentNotStored   = "This delivery did not include the file."
	inlineAttachmentDefaultType = "application/octet-stream"
)

// inlineAttachmentSession is the only conversation whose files this try may read. A role's
// resolved session, an issue or broadcast copy, and a send an agent makes even with its person's
// credential never get inline files. The attempt's pin and the listener's answer must agree.
func inlineAttachmentSession(message model.Message, resolved ResolvedMention, actor model.Actor) string {
	if message.IssueKey != nil || message.BroadcastID != nil ||
		message.Author.Kind != "user" || message.Author.Act != nil ||
		actor.Kind != "user" || actor.Act != nil || !strings.EqualFold(actor.ID, message.Author.ID) ||
		(resolved.Delivery != "steer" && resolved.Delivery != "aside") ||
		!resolved.inlineAttachments || resolved.ResolveError != "" || resolved.SessionID == nil {
		return ""
	}
	session := *resolved.SessionID
	if session != resolved.attemptSessionID || messageTarget(message.Target) != "session:"+session {
		return ""
	}
	return session
}

type inlineAttachmentRef struct {
	slug    string
	version int32 // zero means the latest version at the stored message's time
}

func inlineAttachmentRefs(body, session string) []inlineAttachmentRef {
	if !strings.Contains(body, "dispatch://agent/") {
		return nil
	}
	// Chooser and paste both write dispatch:// links. Use the shared grammar for their
	// spans and owners; Ref.ID indexes the slug alone, so read the version from the span.
	var refs []inlineAttachmentRef
	seen := make(map[inlineAttachmentRef]struct{})
	for _, located := range text.ExtractAt(body, text.Origins{}) {
		if located.Ref.Kind != "artifact" || located.Ref.Session != session {
			continue
		}
		ref := inlineAttachmentRef{slug: located.Ref.ID}
		raw := text.ReferenceAt(body, located.Offset)
		if _, version, ok := strings.Cut(raw[strings.LastIndexByte(raw, '/')+1:], "@v"); ok {
			number, err := strconv.ParseInt(version, 10, 32)
			if err != nil {
				// A version outside the DB's integer column cannot resolve. In particular it
				// must not turn into the unversioned reference.
				number = -1
			}
			ref.version = int32(number)
		}
		if _, duplicate := seen[ref]; !duplicate {
			seen[ref] = struct{}{}
			refs = append(refs, ref)
		}
	}
	return refs
}

// Only the addressed listener send gets this type. The attempt's model has no data field.
// A pointer distinguishes an empty file's base64 string from an omission.
type inlineAttachment struct {
	model.AttachmentOmission
	Data *string `json:"data,omitempty"`
}

type inlineAttachmentFile struct {
	inlineAttachment
	versionID string
	sha       string
	inRow     bool
	inFrame   bool
}

// inlineAttachmentFiles reads one batch of metadata, in reference order. Both the reference and
// the database owner must be the addressed session. An unversioned ref keeps the version it
// named at send time even when a later upload reuses the name. A pinned ref never falls back
// to another version. Neither the bytes nor the connection are held when the file store is read.
func (s *server) inlineAttachmentFiles(ctx context.Context, session string, when time.Time, refs []inlineAttachmentRef) ([]inlineAttachmentFile, error) {
	slugs := make([]string, len(refs))
	versions := make([]int32, len(refs))
	for i, ref := range refs {
		slugs[i], versions[i] = ref.slug, ref.version
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select coalesce(a.name, wanted.slug), v.mime,
		       coalesce(v.size, -1), coalesce(v.id::text, ''), coalesce(v.sha256, ''), v.in_row is true
		from unnest($2::text[], $3::integer[]) with ordinality as wanted(slug, version, ord)
		left join artifacts a on a.ref_key = 'agent/' || $1 || '/' || wanted.slug
			and a.session_id = $1 and a.kind in ('file', 'image')
		left join lateral (
			select id, size, mime, sha256, content is not null as in_row
			from artifact_versions
			where artifact_id = a.id and markdown is null and created_at <= $4
				and (wanted.version = 0 or number = wanted.version)
			order by number desc limit 1
		) v on true
		order by wanted.ord
	`, session, slugs, versions, when)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (inlineAttachmentFile, error) {
		var file inlineAttachmentFile
		var mediaType *string
		err := row.Scan(&file.Name, &mediaType, &file.Size, &file.versionID, &file.sha, &file.inRow)
		file.MediaType = cmp.Or(deref(mediaType), inlineAttachmentDefaultType)
		return file, err
	})
}

// readInlineAttachment is called only for a candidate that fits. The bucket's reader checks the
// hash and refuses corrupt or short content before it reaches EOF. The row path bounds the SQL
// result before transferring the bytea, and verifies the row's hash itself. Backfill can clear
// the inline bytea between the two reads, in which case the same hash names the bucket object.
func (s *server) readInlineAttachment(ctx context.Context, file inlineAttachmentFile) (string, bool) {
	if file.inRow {
		var body []byte
		var storedSize int64
		err := s.deps.Store.Pool.QueryRow(ctx, `
			select case when octet_length(content) = $2 then content end, coalesce(octet_length(content), -1)
			from artifact_versions where id = $1::uuid
		`, file.versionID, file.Size).Scan(&body, &storedSize)
		if err != nil {
			return "", false
		}
		if storedSize >= 0 {
			if storedSize != file.Size || int64(len(body)) != file.Size || files.SHA256(body) != file.sha {
				return "", false
			}
			return base64.StdEncoding.EncodeToString(body), true
		}
	}
	if s.deps.Files == nil || file.sha == "" {
		return "", false
	}
	object, err := s.deps.Files.Get(ctx, file.sha)
	if err != nil {
		return "", false
	}
	defer object.Body.Close()
	if object.Size != file.Size {
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(object.Body, file.Size+1))
	if err != nil || int64(len(body)) != file.Size {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(body), true
}

// preparedInlineAttachments holds the wire string and a separate record of every file. An
// empty reason means the string includes its content, not that the listener accepted it.
type preparedInlineAttachments struct {
	wire  string
	files []model.AttachmentOmission
}

// omissions consumes the metadata after the final listener answer, so retries need not
// reopen files. The listener's acknowledgement is the only proof that content was stored.
func (p preparedInlineAttachments) omissions(stored bool) []model.AttachmentOmission {
	omitted := p.files[:0]
	for _, file := range p.files {
		if file.Reason == "" {
			if stored {
				continue
			}
			file.Reason = inlineAttachmentNotStored
		}
		omitted = append(omitted, file)
	}
	return omitted
}

func (s *server) prepareInlineAttachments(ctx context.Context, session string, pending pendingMessageDelivery) preparedInlineAttachments {
	message := pending.message
	refs := inlineAttachmentRefs(message.Body, session)
	if len(refs) == 0 {
		return preparedInlineAttachments{}
	}
	when := message.CreatedAt
	if message.EditedAt != nil {
		when = *message.EditedAt
	}
	readCtx, cancel := s.clock().WithTimeout(ctx, inlineAttachmentReadLimit)
	defer cancel()
	candidates, err := s.inlineAttachmentFiles(readCtx, session, when, refs)
	if err != nil {
		// The message still goes, with an omission for each reference whose metadata
		// the store could not return. Do not include the store's error in the frame.
		candidates = make([]inlineAttachmentFile, len(refs))
		for i, ref := range refs {
			candidates[i].AttachmentOmission = model.AttachmentOmission{
				Name: ref.slug, MediaType: inlineAttachmentDefaultType, Reason: inlineAttachmentUnreadable,
			}
		}
	}

	return s.packInlineAttachments(readCtx, pending.frame, candidates)
}

// inlineAttachmentStringBytes counts the bytes of a valid UTF-8 value through both JSON
// strings, not including the escaped quotes around it. Postgres returns valid UTF-8.
func inlineAttachmentStringBytes(value string) int {
	n := len(value)
	for _, r := range value {
		switch r {
		case '"', '\\':
			n += 3 // an escaped quote or backslash is two escaped bytes
		case '\b', '\f', '\n', '\r', '\t':
			n += 2 // two-byte escape, then escape the backslash
		case '<', '>', '&':
			n += 6 // \u00xx with its backslash escaped again
		case '\u2028', '\u2029':
			n += 4 // seven escaped bytes for a three-byte rune
		default:
			if r < ' ' {
				n += 6
			}
		}
	}
	return n
}

func (s *server) packInlineAttachments(ctx context.Context, base []byte, candidates []inlineAttachmentFile) preparedInlineAttachments {
	// The base is compact Go JSON, so quotes and backslashes each grow by one byte
	// when put inside the payload string. Count the quotes and syntax of both fields.
	remaining := inlineAttachmentEscapedLimit - len(base) - len(`,"payload":"","dispatch_attachments":"[]"`)
	// Reserve an escaped trailing count: comma, object syntax, and up to 20 decimal digits.
	remaining -= len(`,{\"omitted_count\":}`) + 20
	for _, b := range base {
		if b == '"' || b == '\\' {
			remaining--
		}
	}
	// Give the names in the omission list room first, so file contents cannot
	// crowd them out. A name past the bound is still recorded on the attempt.
	const reasonFieldBytes = len(`,\"reason\":\"\"`)
	seen := make(map[string]struct{})
	for i := range candidates {
		file := &candidates[i]
		if file.versionID != "" {
			if _, duplicate := seen[file.versionID]; duplicate {
				continue
			}
			seen[file.versionID] = struct{}{}
		}
		if file.Reason == "" {
			switch {
			case file.versionID == "":
				file.Reason = inlineAttachmentUnavailable
			case file.Size < 0:
				file.Size = 0
				file.Reason = inlineAttachmentUnreadable
			default:
				file.Reason = inlineAttachmentTooLarge
			}
		}
		file.Size = max(0, file.Size)
		var digits [20]byte
		cost := len(`,{\"name\":\"\",\"media_type\":\"\",\"size\":}`) + reasonFieldBytes +
			len(strconv.AppendInt(digits[:0], file.Size, 10)) +
			inlineAttachmentStringBytes(file.Name) + inlineAttachmentStringBytes(file.MediaType) +
			inlineAttachmentStringBytes(file.Reason)
		if cost <= remaining {
			file.inFrame = true
			remaining -= cost
		}
	}

	rawRemaining := int64(inlineAttachmentRawLimit)
	var attachments []inlineAttachment
	unlisted := 0
	prepared := preparedInlineAttachments{files: make([]model.AttachmentOmission, 0, len(candidates))}
	for _, file := range candidates {
		if file.Reason == "" { // same immutable version as an earlier reference
			continue
		}
		if file.inFrame && file.Reason == inlineAttachmentTooLarge && file.Size <= rawRemaining {
			// Base64 needs no escaping. The data field replaces the reserved reason
			// field, so a small file can give back space.
			extra := len(`,\"data\":\"\"`) + base64.StdEncoding.EncodedLen(int(file.Size)) -
				reasonFieldBytes - inlineAttachmentStringBytes(file.Reason)
			if extra <= remaining {
				if data, ok := s.readInlineAttachment(ctx, file); ok {
					file.Data, file.Reason = &data, ""
					rawRemaining -= file.Size
					remaining -= extra
				} else {
					file.Reason = inlineAttachmentUnreadable
				}
			}
		}
		prepared.files = append(prepared.files, file.AttachmentOmission)
		if file.inFrame {
			attachments = append(attachments, file.inlineAttachment)
		} else {
			unlisted++
		}
	}
	if len(attachments) != 0 || unlisted != 0 {
		encoded := []byte{'['}
		if len(attachments) != 0 {
			encoded, _ = json.Marshal(attachments) // only strings and integers
		}
		if unlisted != 0 {
			if len(attachments) != 0 {
				encoded[len(encoded)-1] = ','
			}
			encoded = append(encoded, `{"omitted_count":`...)
			encoded = strconv.AppendInt(encoded, int64(unlisted), 10)
			encoded = append(encoded, '}', ']')
		}
		prepared.wire = string(encoded)
	}
	return prepared
}
