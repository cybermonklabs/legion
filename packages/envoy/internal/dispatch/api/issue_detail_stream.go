package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const issueDetailPieceBytes = 8 << 10

type issueDetailArray struct {
	count   int
	element func(index int) any
}

type issueDetailStream struct {
	shell    []byte
	arrays   map[string]issueDetailArray
	children []displaymodel.IssueChild
	trees    bool
	tree     func(title string) json.RawMessage
}

type issueDetailOmissionError struct{ err error }

func (e *issueDetailOmissionError) Error() string { return e.err.Error() }

func (e *issueDetailOmissionError) Unwrap() error { return e.err }

func issueTitleTree(title string) json.RawMessage {
	return builtDisplayTree(pmdoc.TextSum(title), title, texttrees.ModeOfKind("issue"))
}

func newIssueDetailStream(trees bool) *issueDetailStream {
	return &issueDetailStream{arrays: map[string]issueDetailArray{}, trees: trees, tree: issueTitleTree}
}

func newIssueDetailV1Stream(read issueDetail, trees bool) (*issueDetailStream, error) {
	stream := newIssueDetailStream(trees)
	read.Blocks = streamedElements(stream, "blocks", read.Blocks)
	read.Artifacts = streamedElements(stream, "artifacts", read.Artifacts)
	read.OpenAsks = streamedElements(stream, "open_asks", read.OpenAsks)
	read.Children = stream.streamedChildren(read.Children)
	return stream.seal(read)
}

func newIssueDetailV2Stream(answer issueReadV2, trees bool) (*issueDetailStream, error) {
	stream := newIssueDetailStream(trees)
	answer.Blocks = streamedPointer(stream, "blocks", answer.Blocks)
	answer.Artifacts = streamedElements(stream, "artifacts", answer.Artifacts)
	answer.OpenAsks = streamedPointer(stream, "open_asks", answer.OpenAsks)
	if answer.Children != nil {
		children := stream.streamedChildren(*answer.Children)
		answer.Children = &children
	}
	return stream.seal(answer)
}

func streamedElements[E any](stream *issueDetailStream, name string, elements []E) []E {
	if len(elements) == 0 {
		return elements
	}
	stream.arrays[name] = issueDetailArray{count: len(elements), element: func(index int) any { return &elements[index] }}
	return []E{}
}

func streamedPointer[E any](stream *issueDetailStream, name string, elements *[]E) *[]E {
	if elements == nil || len(*elements) == 0 {
		return elements
	}
	held := streamedElements(stream, name, *elements)
	return &held
}

func (s *issueDetailStream) streamedChildren(children []displaymodel.IssueChild) []displaymodel.IssueChild {
	if len(children) == 0 {
		return children
	}
	s.children = children
	return []displaymodel.IssueChild{}
}

func (s *issueDetailStream) seal(shell any) (*issueDetailStream, error) {
	encoded, err := json.Marshal(shell)
	if err != nil {
		return nil, err
	}
	s.shell = encoded
	return s, nil
}

type issueDetailPieces struct {
	out io.Writer
	buf []byte
	err error
}

func newIssueDetailPieces(out io.Writer) *issueDetailPieces {
	return &issueDetailPieces{out: out, buf: make([]byte, 0, issueDetailPieceBytes)}
}

func (p *issueDetailPieces) restart(out io.Writer) {
	p.out, p.buf, p.err = out, p.buf[:0], nil
}

func (p *issueDetailPieces) write(body []byte) {
	for len(body) > 0 && p.err == nil {
		if len(p.buf) == cap(p.buf) {
			p.flush()
			continue
		}
		copied := copy(p.buf[len(p.buf):cap(p.buf)], body)
		p.buf, body = p.buf[:len(p.buf)+copied], body[copied:]
	}
}

func (p *issueDetailPieces) text(body string) {
	for len(body) > 0 && p.err == nil {
		if len(p.buf) == cap(p.buf) {
			p.flush()
			continue
		}
		copied := copy(p.buf[len(p.buf):cap(p.buf)], body)
		p.buf, body = p.buf[:len(p.buf)+copied], body[copied:]
	}
}

func (p *issueDetailPieces) value(value any) {
	if p.err != nil {
		return
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		p.err = err
		return
	}
	p.write(encoded)
}

func (p *issueDetailPieces) flush() {
	if p.err == nil && len(p.buf) > 0 {
		_, p.err = p.out.Write(p.buf)
	}
	p.buf = p.buf[:0]
}

func (s *issueDetailStream) write(ctx context.Context, p *issueDetailPieces, omitted []string) error {
	for _, member := range omitted {
		if !strings.HasPrefix(member, "/") {
			return &issueDetailOmissionError{fmt.Errorf("asof: %q is not a JSON pointer to a member", member)}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(s.shell))
	if _, err := decoder.Token(); err != nil {
		return err
	}
	p.text("{")
	first := true
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		name, _ := token.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		below, gone := omittedBelow(omitted, name)
		if gone {
			continue
		}
		if !first {
			p.text(",")
		}
		first = false
		p.value(name)
		p.text(":")
		if err := s.writeMember(ctx, p, name, value, below); err != nil {
			return err
		}
	}
	p.text("}\n")
	p.flush()
	return p.err
}

func (s *issueDetailStream) writeMember(ctx context.Context, p *issueDetailPieces, name string, value json.RawMessage, below []string) error {
	if name == "children" && len(s.children) > 0 {
		if len(below) > 0 {
			return &issueDetailOmissionError{fmt.Errorf("asof: the issue's children are written as they are read, leaving out none of %s", strings.Join(below, ", "))}
		}
		return s.writeChildren(ctx, p)
	}
	if array, streamed := s.arrays[name]; streamed {
		return s.writeArray(ctx, p, array, below)
	}
	if len(below) > 0 {
		omitted, err := asof.OmitAbsent(value, below)
		if err != nil {
			return &issueDetailOmissionError{err}
		}
		value = omitted
	}
	p.write(value)
	return p.err
}

func (s *issueDetailStream) writeArray(ctx context.Context, p *issueDetailPieces, array issueDetailArray, below []string) error {
	var every []string
	numbered := map[string][]string{}
	for _, pointer := range below {
		segment, rest := cutPointer(pointer)
		if rest == "" {
			return &issueDetailOmissionError{fmt.Errorf("asof: the pointer segment %q names an element of an array, not a member of an object", segment)}
		}
		if segment == "*" {
			every = append(every, rest)
		} else {
			numbered[segment] = append(numbered[segment], rest)
		}
	}
	p.text("[")
	for index := range array.count {
		if err := ctx.Err(); err != nil {
			return err
		}
		element, err := json.Marshal(array.element(index))
		if err != nil {
			return err
		}
		if members := append(slices.Clip(every), numbered[strconv.Itoa(index)]...); len(members) > 0 {
			if element, err = asof.OmitAbsent(element, members); err != nil {
				return &issueDetailOmissionError{err}
			}
		}
		if index > 0 {
			p.text(",")
		}
		p.write(element)
		if p.err != nil {
			return p.err
		}
	}
	p.text("]")
	return p.err
}

func (s *issueDetailStream) writeChildren(ctx context.Context, p *issueDetailPieces) error {
	p.text("[")
	for index := range s.children {
		if err := ctx.Err(); err != nil {
			return err
		}
		if index > 0 {
			p.text(",")
		}
		s.writeChild(p, &s.children[index])
		if p.err != nil {
			return p.err
		}
	}
	p.text("]")
	return p.err
}

func (s *issueDetailStream) writeChild(p *issueDetailPieces, child *displaymodel.IssueChild) {
	p.text(`{"key":`)
	p.value(child.Key)
	p.text(`,"title":`)
	p.value(child.Title)
	s.writeTitleTree(p, child.Title)
	p.text(`,"status":`)
	p.value(child.Status)
	p.text(`,"subtree_done":`)
	p.text(strconv.Itoa(child.SubtreeDone))
	p.text(`,"subtree_total":`)
	p.text(strconv.Itoa(child.SubtreeTotal))
	p.text(`,"active_at":`)
	p.value(child.ActiveAt)
	p.text(`,"external_links":`)
	p.value(child.ExternalLinks)
	if len(child.Needs) > 0 {
		p.text(`,"needs":`)
		p.value(child.Needs)
	}
	p.text(`,"blockers":`)
	if child.Blockers == nil {
		p.text("null")
	} else {
		p.text("[")
		for at := range child.Blockers {
			if at > 0 {
				p.text(",")
			}
			blocker := &child.Blockers[at]
			p.text(`{"key":`)
			p.value(blocker.Key)
			p.text(`,"title":`)
			p.value(blocker.Title)
			s.writeTitleTree(p, blocker.Title)
			p.text(`,"status":`)
			p.value(blocker.Status)
			p.text("}")
		}
		p.text("]")
	}
	if child.Claim != nil {
		p.text(`,"claim":`)
		p.value(child.Claim)
	}
	p.text("}")
}

func (s *issueDetailStream) writeTitleTree(p *issueDetailPieces, title string) {
	if !s.trees || title == "" || p.err != nil {
		return
	}
	tree := s.tree(title)
	if len(tree) == 0 {
		return
	}
	encoded, err := json.Marshal(json.RawMessage(tree))
	if err != nil {
		p.err = err
		return
	}
	p.text(`,"title_tree":`)
	p.write(encoded)
}

func cutPointer(pointer string) (segment, rest string) {
	segment = pointer[1:]
	if at := strings.IndexByte(segment, '/'); at >= 0 {
		return segment[:at], segment[at:]
	}
	return segment, ""
}

func omittedBelow(omitted []string, name string) (below []string, gone bool) {
	for _, pointer := range omitted {
		segment, rest := cutPointer(pointer)
		if strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~") != name {
			continue
		}
		if rest == "" {
			return nil, true
		}
		below = append(below, rest)
	}
	return below, false
}

type issueDetailDigest struct {
	size  int64
	plain hash.Hash
	coder *gzip.Writer
}

func (d *issueDetailDigest) Write(body []byte) (int, error) {
	d.size += int64(len(body))
	if d.plain != nil {
		_, _ = d.plain.Write(body)
	}
	if d.coder != nil {
		return d.coder.Write(body)
	}
	return len(body), nil
}

func (s *server) writeIssueDetail(w http.ResponseWriter, r *http.Request, stream *issueDetailStream) {
	ctx := r.Context()
	past := pastAnswerIn(ctx)
	var omitted []string
	if past != nil {
		omitted = past.leftOut()
	}
	route, mounted := mountedRoute(ctx)
	tagged := mounted && route.tagsItsAnswers()
	takesGzip := AcceptsEncoding(r.Header.Get("Accept-Encoding"), compressedEncoding)
	digest := &issueDetailDigest{}
	var coded hash.Hash
	if tagged {
		digest.plain = sha256.New()
		if takesGzip {
			coded = sha256.New()
			digest.coder = acquireGzip(coded)
			defer releaseGzip(digest.coder)
		}
	}
	pieces := newIssueDetailPieces(digest)
	err := stream.write(ctx, pieces, omitted)
	if err == nil && digest.coder != nil {
		err = digest.coder.Close()
	}
	if err != nil {
		var omission *issueDetailOmissionError
		if past != nil && errors.As(err, &omission) {
			past.refuseStream(err.Error())
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	compressed := takesGzip && digest.size >= compressibleMinimum
	if past != nil && !past.prepareStream(omitted) {
		return
	}
	header := w.Header()
	header.Set("Content-Type", "application/json")
	if tagged {
		sum := digest.plain
		if compressed {
			sum = coded
		}
		tag := quotedTag(sum.Sum(nil))
		header.Set("ETag", tag)
		revalidateEachUse(header)
		if ifNoneMatchMatches(r.Header.Values("If-None-Match"), tag) {
			header.Del("Content-Type")
			header.Del("Content-Encoding")
			header.Del("Content-Length")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	var out io.Writer = w
	var coder *gzip.Writer
	if compressed {
		header.Del("Content-Length")
		header.Set("Content-Encoding", compressedEncoding)
		coder = acquireGzip(w)
		defer releaseGzip(coder)
		out = coder
	}
	w.WriteHeader(http.StatusOK)
	pieces.restart(out)
	err = stream.write(ctx, pieces, omitted)
	if err == nil && coder != nil {
		err = coder.Close()
	}
	if err != nil {
		accesslog.ClosedByClient(w, err)
		panic(http.ErrAbortHandler)
	}
}
