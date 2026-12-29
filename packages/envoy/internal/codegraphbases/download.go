package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
)

// ReadManifest checks the manifest's bytes and identity against the named index entry.
func (s Store) ReadManifest(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, entry Entry) (Manifest, error) {
	return s.readObjectManifest(ctx, bucket, repo, repositoryID, engineHash, entry, io.Discard)
}

func (s Store) readObjectManifest(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, entry Entry, dst io.Writer) (_ Manifest, err error) {
	if entry.RepositoryID != repositoryID {
		return Manifest{}, fmt.Errorf("%w: manifest belongs to repository ID %d, expected %d", ErrObjectIntegrity, entry.RepositoryID, repositoryID)
	}
	prefix, err := GenerationPrefix(repo, repositoryID, engineHash, entry.Generation)
	if err != nil {
		return Manifest{}, err
	}
	ref := entry.Manifest
	if err := validateObjectRef(ref, prefix+"manifest.json"); err != nil {
		return Manifest{}, err
	}
	r, err := s.exactReader(ctx, bucket, ref)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { err = finishStoreRead(r, bucket, ref.Object, err) }()
	h := sha256.New()
	bounded := &io.LimitedReader{R: r, N: ref.Size}
	manifest, err := decodeObjectManifest(io.TeeReader(bounded, io.MultiWriter(dst, h)))
	if err != nil {
		return Manifest{}, fmt.Errorf("read manifest gs://%s/%s: %w", bucket, ref.Object, err)
	}
	if err := checkStreamEnd(r, "manifest"); err != nil {
		return Manifest{}, err
	}
	got := Digest{Size: ref.Size - bounded.N, SHA256: hex.EncodeToString(h.Sum(nil))}
	if err := compareDigest("manifest", ref.digest(), got); err != nil {
		return Manifest{}, err
	}
	if err := matchManifest(manifest, repo, engineHash, entry); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func decodeObjectManifest(r io.Reader) (Manifest, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Manifest{}, err
	}
	var manifest Manifest
	if err := decodeStoreRecord(data, &manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func verifyFetchedBase(ctx context.Context, dir, repo string, repositoryID int64, engine string, entry Entry) error {
	manifest, err := localManifest(dir, repo, repositoryID, engine, entry.Generation)
	if err != nil {
		return err
	}
	if err := matchManifest(manifest, repo, engine, entry); err != nil {
		return err
	}
	prefix, err := GenerationPrefix(repo, repositoryID, engine, entry.Generation)
	if err != nil {
		return err
	}
	if err := validateObjectRef(entry.Manifest, prefix+"manifest.json"); err != nil {
		return err
	}
	if err := validateObjectRef(entry.Database, prefix+"codegraph.db.zst"); err != nil {
		return err
	}
	if err := validateObjectDigest(entry.Raw, "raw database"); err != nil {
		return err
	}
	body, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	hash := sha256.Sum256(body)
	if err := compareDigest("installed manifest", entry.Manifest.digest(), Digest{Size: int64(len(body)), SHA256: hex.EncodeToString(hash[:])}); err != nil {
		return err
	}
	raw, err := readSealedDatabase(ctx, dir, func(input io.Reader) error {
		_, err := io.Copy(io.Discard, io.LimitReader(input, entry.Raw.Size))
		return err
	})
	if err != nil {
		return err
	}
	return compareDigest("installed database", entry.Raw, raw)
}

// Download verifies a generation into an existing reserved directory. The caller owns the
// directory, including cleanup on failure and renaming it into the base store on success.
func (s Store) Download(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, entry Entry, stagingDir string) (int64, error) {
	prefix, err := GenerationPrefix(repo, repositoryID, engineHash, entry.Generation)
	if err != nil {
		return 0, err
	}
	if err := validateObjectRef(entry.Database, prefix+"codegraph.db.zst"); err != nil {
		return 0, err
	}
	if err := validateObjectDigest(entry.Raw, "raw database"); err != nil {
		return 0, err
	}
	if err := createSyncedBaseFile(stagingDir, "manifest.json", 0600, func(dst io.Writer) error {
		_, err := s.readObjectManifest(ctx, bucket, repo, repositoryID, engineHash, entry, dst)
		return err
	}); err != nil {
		return 0, err
	}
	if err := createSyncedBaseFile(stagingDir, "codegraph.db", 0400, func(dst io.Writer) error {
		return s.downloadDatabase(ctx, bucket, entry, dst)
	}); err != nil {
		return 0, err
	}
	if err := createSyncedBaseFile(stagingDir, "lease", 0600, func(io.Writer) error { return nil }); err != nil {
		return 0, err
	}
	if err := createSyncedBaseFile(stagingDir, "source-bucket", 0600, func(dst io.Writer) error {
		_, err := io.WriteString(dst, bucket+"\n")
		return err
	}); err != nil {
		return 0, err
	}
	if err := syncDirectory(stagingDir); err != nil {
		return 0, fmt.Errorf("sync staging directory %s: %w", stagingDir, err)
	}
	return entry.Database.Size, nil
}

func createSyncedBaseFile(dir, leaf string, mode fs.FileMode, write func(io.Writer) error) error {
	path := filepath.Join(dir, leaf)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	err = write(f)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("stage %s: %w", path, err)
	}
	return nil
}

func (s Store) downloadDatabase(ctx context.Context, bucket string, entry Entry, dst io.Writer) (err error) {
	ref := entry.Database
	r, err := s.exactReader(ctx, bucket, ref)
	if err != nil {
		return err
	}
	defer func() { err = finishStoreRead(r, bucket, ref.Object, err) }()
	compressedHash := sha256.New()
	bounded := &io.LimitedReader{R: r, N: ref.Size + 1}
	var mediaErr error
	compressed := downloadReaderFunc(func(p []byte) (int, error) {
		n, err := bounded.Read(p)
		if err != nil && err != io.EOF {
			mediaErr = err
		}
		return n, err
	})
	compressedStream := io.TeeReader(compressed, compressedHash)
	decoder, err := zstd.NewReader(compressedStream, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return fmt.Errorf("open compressed database: %w", err)
	}
	defer decoder.Close()
	decompressed := downloadReaderFunc(func(p []byte) (int, error) {
		n, err := decoder.Read(p)
		if mediaErr != nil {
			return n, fmt.Errorf("read compressed database: %w", mediaErr)
		}
		if err != nil && err != io.EOF {
			return n, fmt.Errorf("%w: decompress database: %v", ErrObjectIntegrity, err)
		}
		return n, err
	})
	rawHash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, rawHash), io.LimitReader(decompressed, entry.Raw.Size))
	if err != nil {
		return err
	}
	if err := checkStreamEnd(decompressed, "raw database"); err != nil {
		return err
	}
	if err := compareDigest("raw database", entry.Raw, Digest{Size: n, SHA256: hex.EncodeToString(rawHash.Sum(nil))}); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, compressedStream); err != nil {
		return fmt.Errorf("read compressed database: %w", err)
	}
	gotCompressed := Digest{Size: ref.Size + 1 - bounded.N, SHA256: hex.EncodeToString(compressedHash.Sum(nil))}
	return compareDigest("compressed database", ref.digest(), gotCompressed)
}

type downloadReaderFunc func([]byte) (int, error)

func (read downloadReaderFunc) Read(p []byte) (int, error) { return read(p) }

func checkStreamEnd(r io.Reader, name string) error {
	_, err := io.CopyN(io.Discard, r, 1)
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return fmt.Errorf("finish reading %s: %w", name, err)
	}
	return fmt.Errorf("%w: %s exceeds the expected size", ErrObjectIntegrity, name)
}

func compareDigest(name string, want, got Digest) error {
	if got.Size != want.Size {
		return fmt.Errorf("%w: %s has %d bytes, expected %d", ErrObjectIntegrity, name, got.Size, want.Size)
	}
	if got.SHA256 != want.SHA256 {
		return fmt.Errorf("%w: %s SHA-256 is %s, expected %s", ErrObjectIntegrity, name, got.SHA256, want.SHA256)
	}
	return nil
}
