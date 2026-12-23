// Package rolegeneration keeps a role's holder generation in one Cloud Storage object, the
// authority outside the NATS store that a recovery raises before the role service serves again.
// The object's body is the JSON of Body: generation, recovery_id, state, from and stamp. The
// generation starts at 1, only rises and stays at or below MaxGeneration.
//
// Every update is a compare-and-set on the object's Cloud Storage generation number, which never
// repeats: it reads the body and that number, then writes with ifGenerationMatch set to the
// number, so a write lands only on the copy it was decided from. A writer whose condition fails
// (412) reads again and decides again. A creation is a write with ifGenerationMatch=0 and no read
// before it (storage.Conditions{DoesNotExist: true}); when an object already exists, the creation
// changes nothing and answers the existing generation, so a repeated creation never advances one.
// The package refuses a body it cannot read whole and never writes a lower generation.
//
// Open takes its credentials from Application Default Credentials and nothing else, as the Cloud
// Storage client does (STORAGE_EMULATOR_HOST, which the client honours, points it at a fake).
// The package imports neither NATS nor Pulumi, so a recovery can run it with neither the store nor
// the role service up.
//
// It sits outside internal/ so that the infra/ CLI (envoy-infra roles generation) and the role
// service import one implementation; its fake of Cloud Storage is rolegeneration/rolegenerationtest.
package rolegeneration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
)

var (
	// ErrNoObject is the refusal of a read of an object that does not exist. Advance answers it
	// with no object, which only CreateAt creates.
	ErrNoObject = errors.New("rolegeneration: the generation object does not exist")
	// ErrUnreadable is the refusal of a stored body that is not exactly a body Decode reads.
	ErrUnreadable = errors.New("rolegeneration: the generation object's body is unreadable")
	// ErrWriteRefused is Encode's refusal of a body it will not write, before any request: one
	// Decode would refuse, or one whose encoding is over MaxBodyBytes. The object is unchanged.
	ErrWriteRefused = errors.New("rolegeneration: the write was refused")
	// ErrInvalidURI is the refusal of an object address that is not gs://<bucket>/<name>.
	ErrInvalidURI = errors.New("rolegeneration: the object address is not gs://<bucket>/<name>")
	// ErrPrecondition is Cloud Storage's 412 to a conditional write: the object was not the copy
	// the write was decided from (Replace), or already existed (Create).
	ErrPrecondition = errors.New("rolegeneration: the generation object is not the copy the write expected")
	// ErrLowerGeneration is the refusal of a write that would lower the generation.
	ErrLowerGeneration = errors.New("rolegeneration: the write would lower the generation")
	// ErrMaxGeneration is Advance's refusal of an object already at MaxGeneration.
	ErrMaxGeneration = errors.New("rolegeneration: the generation is at its maximum")
)

// MaxBodyBytes keeps reads bounded without allowing a write to store a body those reads refuse.
const MaxBodyBytes = 64 << 10

// Copy is one read of the object: its body, the bytes it was read from, and the Cloud Storage
// generation number of the object those bytes are, the token a Replace decided from it matches.
type Copy struct {
	Body             Body
	Raw              []byte
	ObjectGeneration int64
}

// Object is the one Cloud Storage object that holds a role's holder generation.
type Object struct {
	handle *storage.ObjectHandle
}

// ParseURI reads gs://<bucket>/<name> into its bucket and object name, both non-empty; the name is
// everything after the bucket's slash and may hold more slashes. Other forms wrap ErrInvalidURI.
func ParseURI(uri string) (bucket, name string, err error) {
	rest, ok := strings.CutPrefix(uri, "gs://")
	if !ok {
		return "", "", fmt.Errorf("%w: %q has no gs:// prefix", ErrInvalidURI, uri)
	}
	bucket, name, ok = strings.Cut(rest, "/")
	if !ok || bucket == "" || name == "" {
		return "", "", fmt.Errorf("%w: %q names no bucket or no object", ErrInvalidURI, uri)
	}
	return bucket, name, nil
}

// New is the object bucket/name reached through client, whose reads may go through the JSON API
// (storage.WithJSONReads(), as Open's client) or the XML API: both answer the object generation.
func New(client *storage.Client, bucket, name string) *Object {
	return &Object{handle: client.Bucket(bucket).Object(name)}
}

// Open is the object uri names (ParseURI) reached through a client of its own, which reads through
// the JSON API and takes Application Default Credentials. It refuses an invalid URI with
// ErrInvalidURI before creating a client. The function it answers closes that client.
func Open(ctx context.Context, uri string) (*Object, func() error, error) {
	bucket, name, err := ParseURI(uri)
	if err != nil {
		return nil, nil, err
	}
	client, err := storage.NewClient(ctx, storage.WithJSONReads())
	if err != nil {
		return nil, nil, fmt.Errorf("rolegeneration: open a Cloud Storage client: %w", err)
	}
	return New(client, bucket, name), client.Close, nil
}

// uri is the object's gs:// address, for errors.
func (o *Object) uri() string { return "gs://" + o.handle.BucketName() + "/" + o.handle.ObjectName() }

// Read reads the whole body and the object generation number the reader answered with it. A
// missing object is an error wrapping ErrNoObject and storage.ErrObjectNotExist; a body Decode
// refuses, one over MaxBodyBytes among them, wraps ErrUnreadable; a reader that answers no positive
// object generation is refused, since no write could be decided from it.
func (o *Object) Read(ctx context.Context) (Copy, error) {
	r, err := o.handle.NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return Copy{}, fmt.Errorf("read %s: %w: %w", o.uri(), ErrNoObject, err)
	}
	if err != nil {
		return Copy{}, fmt.Errorf("read %s: %w", o.uri(), err)
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, MaxBodyBytes+1))
	if err != nil {
		return Copy{}, fmt.Errorf("read %s: %w", o.uri(), err)
	}
	generation := r.Attrs.Generation
	if generation <= 0 {
		return Copy{}, fmt.Errorf("read %s: Cloud Storage answered no object generation (%d) with the body", o.uri(), generation)
	}
	body, err := Decode(raw)
	if err != nil {
		return Copy{}, fmt.Errorf("read %s (object generation %d): %w", o.uri(), generation, err)
	}
	return Copy{Body: body, Raw: raw, ObjectGeneration: generation}, nil
}

// Create writes b only where no object exists (ifGenerationMatch=0) and answers the new object
// generation. Where one exists, Cloud Storage's 412 is an error wrapping both ErrPrecondition and
// the *googleapi.Error, and the object is left as it is.
func (o *Object) Create(ctx context.Context, b Body) (int64, error) {
	return o.write(ctx, o.handle.If(storage.Conditions{DoesNotExist: true}), b)
}

// Replace writes next only while the object is still the copy read was (ifGenerationMatch set to
// read.ObjectGeneration), and answers the new object generation. Before any request it refuses a
// next generation below read's (ErrLowerGeneration) and a read with no positive object generation,
// which would make the condition empty or ask for absence. A 412 is an error as Create's.
func (o *Object) Replace(ctx context.Context, read Copy, next Body) (int64, error) {
	if read.ObjectGeneration <= 0 {
		return 0, fmt.Errorf("replace %s: %d is no object generation to match", o.uri(), read.ObjectGeneration)
	}
	if next.Generation < read.Body.Generation {
		return 0, fmt.Errorf("replace %s: %w: generation %d is below the %d read", o.uri(), ErrLowerGeneration, next.Generation, read.Body.Generation)
	}
	return o.write(ctx, o.handle.If(storage.Conditions{GenerationMatch: read.ObjectGeneration}), next)
}

// write stores b's encoding through handle, which carries the write's condition, in one non-retried
// multipart request (ChunkSize 0), keeping the client's CRC32C check of the stored bytes, and
// answers the new object generation. A write that fails ends its context before the writer closes,
// so a writer never completes an upload with part of the body.
func (o *Object) write(ctx context.Context, handle *storage.ObjectHandle, b Body) (int64, error) {
	raw, err := b.Encode()
	if err != nil {
		return 0, fmt.Errorf("write %s: %w", o.uri(), err)
	}
	writing, stop := context.WithCancel(ctx)
	defer stop()
	w := handle.NewWriter(writing)
	w.ChunkSize = 0
	w.ContentType = "application/json"
	if _, err := w.Write(raw); err != nil {
		stop()
		if closed := w.Close(); closed != nil {
			err = closed
		}
		return 0, o.writeFailed(err)
	}
	if err := w.Close(); err != nil {
		return 0, o.writeFailed(err)
	}
	generation := w.Attrs().Generation
	if generation <= 0 {
		return 0, fmt.Errorf("write %s: Cloud Storage answered no object generation (%d)", o.uri(), generation)
	}
	return generation, nil
}

// writeFailed is a write's error, wrapping ErrPrecondition beside the *googleapi.Error where
// Cloud Storage answered 412.
func (o *Object) writeFailed(err error) error {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed {
		return fmt.Errorf("write %s: %w: %w", o.uri(), ErrPrecondition, err)
	}
	return fmt.Errorf("write %s: %w", o.uri(), err)
}

// Advance raises the generation for the recovery recoveryID and answers the generation the object
// then holds. Where the object's recovery_id is already recoveryID it changes nothing and answers
// the current generation, so a recovery that runs it again makes no second step. Otherwise it
// writes the generation plus 1, recoveryID, state moving, and from and stamp null, by Replace on
// the copy it read. A 412 means another writer changed the object since: it reads again and
// decides again until a write lands, the id matches, or ctx ends. With no object it answers an
// error wrapping ErrNoObject: only CreateAt creates. An object already at MaxGeneration is refused
// with ErrMaxGeneration and no write.
func (o *Object) Advance(ctx context.Context, recoveryID string) (int64, error) {
	if recoveryID == "" {
		return 0, fmt.Errorf("advance %s: the recovery id is empty", o.uri())
	}
	for {
		current, err := o.Read(ctx)
		if err != nil {
			return 0, fmt.Errorf("advance: %w", err)
		}
		if current.Body.RecoveryID == recoveryID {
			return current.Body.Generation, nil
		}
		if current.Body.Generation >= MaxGeneration {
			return 0, fmt.Errorf("advance %s: %w: generation %d", o.uri(), ErrMaxGeneration, current.Body.Generation)
		}
		next := Body{Generation: current.Body.Generation + 1, RecoveryID: recoveryID, State: Moving}
		_, err = o.Replace(ctx, current, next)
		if err == nil {
			return next.Generation, nil
		}
		if !errors.Is(err, ErrPrecondition) {
			return 0, fmt.Errorf("advance: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return 0, fmt.Errorf("advance %s: %w", o.uri(), err)
		}
	}
}

// CreateAt only creates: it writes generation at, recoveryID and state moving where no object
// exists, by Create with no read before it, and answers at. Where an object exists (412), it
// reads it and answers its generation unchanged, whatever its recovery id: it never turns the
// refusal into an advance. It refuses an at outside 1 to MaxGeneration and an empty recoveryID
// before any request.
func (o *Object) CreateAt(ctx context.Context, recoveryID string, at int64) (int64, error) {
	if at < 1 || at > MaxGeneration {
		return 0, fmt.Errorf("create %s: generation %d is not from 1 to %d", o.uri(), at, MaxGeneration)
	}
	if recoveryID == "" {
		return 0, fmt.Errorf("create %s: the recovery id is empty", o.uri())
	}
	_, err := o.Create(ctx, Body{Generation: at, RecoveryID: recoveryID, State: Moving})
	if err == nil {
		return at, nil
	}
	if !errors.Is(err, ErrPrecondition) {
		return 0, fmt.Errorf("create: %w", err)
	}
	existing, err := o.Read(ctx)
	if err != nil {
		return 0, fmt.Errorf("create %s, which exists already: %w", o.uri(), err)
	}
	return existing.Body.Generation, nil
}
