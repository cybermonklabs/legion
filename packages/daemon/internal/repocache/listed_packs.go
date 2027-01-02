package repocache

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const retireAfter = 2 * signedLife

const signConcurrency = 8

type listedSet struct {
	store   bucketStore
	refs    json.RawMessage
	objects []listedObject
}

type listedObject struct {
	name  string
	local localObject
}

func (o listedObject) same(other listedObject) bool {
	return o.name == other.name && o.local.Size == other.local.Size && o.local.SHA256 == other.local.SHA256
}

func (s *listedSet) holds(name string) bool {
	return s != nil && slices.ContainsFunc(s.objects, func(o listedObject) bool { return o.name == name })
}

func (s *listedSet) holdsSame(o listedObject) bool {
	return s != nil && slices.ContainsFunc(s.objects, o.same)
}

func (s *listedSet) lists(next *listedSet) bool {
	return s != nil && bytes.Equal(s.refs, next.refs) && slices.EqualFunc(s.objects, next.objects, listedObject.same)
}

type packDigest struct {
	size    int64
	modTime time.Time
	inode   uint64
	local   localObject
}

type absence struct {
	since   time.Time
	version objectVersion
}

func (c *cache) syncPacks(ctx context.Context) {
	if c.opts.Bucket == "" {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, min(c.opts.Refresh, workspace.FetchTimeout))
	defer cancel()
	if err := c.publishPacks(bounded); err != nil && ctx.Err() == nil {
		c.opts.Log(fmt.Sprintf("publish the packs to bucket %s failed; /packs keeps the set it had, and the next refresh tries again: %s", c.opts.Bucket, oneLine(err)))
	}
}

func (c *cache) syncUnlisted(ctx context.Context) {
	if c.health.Load().Ready && c.listed.Load() == nil {
		c.syncPacks(ctx)
	}
}

func (c *cache) publishPacks(ctx context.Context) error {
	if c.store == nil {
		store, err := openCacheBucket(ctx, c.opts.Bucket, c.opts.Repo)
		if err != nil {
			return fmt.Errorf("open bucket %s: %w", c.opts.Bucket, err)
		}
		c.store = store
	}
	next, inventory, err := c.snapshotSet()
	if err != nil {
		return err
	}
	stored := c.listBucket(ctx)
	current := c.listed.Load()
	if current.lists(next) {
		if stored == nil {
			c.dropHeldRecords(current, inventory)
			return nil
		}
		if _, _, err := c.putObjects(ctx, current, current, stored); err != nil {
			return err
		}
		c.retire(ctx, current, inventory, stored, c.clock.Now())
		return nil
	}
	uploaded, reused, err := c.putObjects(ctx, next, current, stored)
	if err != nil {
		return err
	}
	c.setListed(next)
	switched := c.clock.Now()
	if current == nil || uploaded+reused > 0 {
		c.opts.Log(fmt.Sprintf("listed %d packs and indexes in bucket %s, %d of them uploaded now, %d reused as the bucket held them", len(next.objects), c.opts.Bucket, uploaded, reused))
	}
	if stored == nil {
		c.dropHeldRecords(next, inventory)
		return nil
	}
	c.retire(ctx, next, inventory, stored, switched)
	return nil
}

func (c *cache) listBucket(ctx context.Context) map[string]storedObject {
	stored, foreign, err := c.store.list(ctx)
	if err != nil {
		c.opts.Log("list the bucket's packs to put back those the listed set names and retire those no set names; tried again at the next sync: " + oneLine(err))
		return nil
	}
	for _, name := range foreign {
		if !c.foreign[name] {
			c.foreign[name] = true
			c.opts.Log(fmt.Sprintf("bucket %s holds %s under the repository's prefix, which is no pack or index the cache writes: it is left as it is", c.opts.Bucket, name))
		}
	}
	return stored
}

func (c *cache) putObjects(ctx context.Context, set, current *listedSet, stored map[string]storedObject) (uploaded, reused int, err error) {
	for _, object := range set.objects {
		listed := current.holdsSame(object)
		if _, held := stored[object.name]; listed && (stored == nil || held) {
			continue
		}
		// arch: sends id=daemon-storage-cache in="Legion daemon" to="Cloud Storage" via="Google Cloud Storage or Amazon S3 API" crosses="Git packs and indexes for workspace provisioning" direction="two-way" when="runtime.kubernetes.repository_cache.bucket"
		wrote, err := c.store.put(ctx, object.name, object.local)
		if err != nil {
			if listed {
				err = fmt.Errorf("put back %s, which the listed set names and bucket %s no longer held: %w", object.name, c.opts.Bucket, err)
			}
			return uploaded, reused, err
		}
		if wrote {
			uploaded++
		} else {
			reused++
		}
		switch {
		case listed && wrote:
			c.opts.Log(fmt.Sprintf("bucket %s no longer held %s, which the listed set names: uploaded it again", c.opts.Bucket, object.name))
		case listed:
			c.opts.Log(fmt.Sprintf("bucket %s no longer held %s, which the listed set names, and held it whole again when the cache came to upload it: took it as it was", c.opts.Bucket, object.name))
		}
	}
	return uploaded, reused, nil
}

func (c *cache) snapshotSet() (*listedSet, map[string]bool, error) {
	entries, err := c.snapshot()
	if err != nil {
		return nil, nil, fmt.Errorf("take the clone's refs and packs: %w", err)
	}
	defer closeEntries(entries)
	type packFile struct {
		path string
		file *os.File
	}
	set := &listedSet{store: c.store}
	var refs []workspace.PackRef
	found := map[string]packFile{}
	for _, entry := range entries {
		path := entry.header.Name
		switch {
		case entry.header.Typeflag == tar.TypeDir:
		case strings.HasPrefix(path, packDir):
			name, err := c.store.objectName(path)
			if err != nil {
				return nil, nil, err
			}
			found[name] = packFile{path: filepath.Join(c.dir, filepath.FromSlash(path)), file: entry.file}
		default:
			refs = append(refs, workspace.PackRef{Path: path, Bytes: entry.body})
		}
	}
	if set.refs, err = json.Marshal(refs); err != nil {
		return nil, nil, fmt.Errorf("encode the clone's refs: %w", err)
	}
	inventory := map[string]bool{}
	digests := map[string]packDigest{}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		inventory[name] = true
		stem, pack := strings.CutSuffix(name, ".pack")
		if !pack {
			if _, paired := found[strings.TrimSuffix(name, ".idx")+".pack"]; !paired {
				c.leaveOut(name, found[name].path, "an index without its pack")
			}
			continue
		}
		index, paired := found[stem+".idx"]
		if !paired {
			c.leaveOut(name, found[name].path, "a pack without its index")
			continue
		}
		packLocal, err := c.digest(found[name].path, found[name].file, digests)
		if err != nil {
			return nil, nil, err
		}
		indexLocal, err := c.digest(index.path, index.file, digests)
		if err != nil {
			return nil, nil, err
		}
		set.objects = append(set.objects, listedObject{name: name, local: packLocal}, listedObject{name: stem + ".idx", local: indexLocal})
	}
	c.digests = digests
	return set, inventory, nil
}

func (c *cache) leaveOut(name, path, what string) {
	if c.lone[name] {
		return
	}
	c.lone[name] = true
	c.opts.Log(fmt.Sprintf("the clone holds %s, %s; git reads no pack without its index, so it is left out of the listed set and not uploaded", path, what))
}

func (c *cache) digest(path string, file *os.File, next map[string]packDigest) (localObject, error) {
	info, err := file.Stat()
	if err != nil {
		return localObject{}, fmt.Errorf("stat %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return localObject{}, fmt.Errorf("stat %s: the system answered no inode", path)
	}
	seen := packDigest{size: info.Size(), modTime: info.ModTime(), inode: uint64(stat.Ino)}
	if kept, ok := c.digests[path]; ok && kept.size == seen.size && kept.modTime.Equal(seen.modTime) && kept.inode == seen.inode {
		next[path] = kept
		return kept.local, nil
	}
	local, err := localObjectOf(path)
	if err != nil {
		return localObject{}, err
	}
	if local.Size != seen.size {
		return localObject{}, fmt.Errorf("%s changed while the cache read it: %d bytes, then %d", path, seen.size, local.Size)
	}
	seen.local = local
	next[path] = seen
	return local, nil
}

func (c *cache) retire(ctx context.Context, set *listedSet, inventory map[string]bool, stored map[string]storedObject, switched time.Time) {
	for name := range c.absent {
		if _, ok := stored[name]; !ok {
			delete(c.absent, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		object := stored[name]
		if inventory[name] || set.holds(name) {
			delete(c.absent, name)
			continue
		}
		record, ok := c.absent[name]
		if !ok || record.version != object.objectVersion {
			record = absence{since: switched, version: object.objectVersion}
			c.absent[name] = record
		}
		if switched.Sub(record.since) < retireAfter {
			continue
		}
		deleted, err := set.store.deleteObject(ctx, object)
		if err != nil {
			c.opts.Log(fmt.Sprintf("retire %s from bucket %s failed; tried again at the next sync: %s", name, c.opts.Bucket, oneLine(err)))
			continue
		}
		delete(c.absent, name)
		if deleted {
			c.opts.Log(fmt.Sprintf("deleted %s from bucket %s: neither the clone nor the listed set has held it since %s", name, c.opts.Bucket, record.since.UTC().Format(time.RFC3339)))
		}
	}
}

func (c *cache) dropHeldRecords(set *listedSet, inventory map[string]bool) {
	for name := range c.absent {
		if inventory[name] || set.holds(name) {
			delete(c.absent, name)
		}
	}
}

const packsWriteBound = 30 * time.Second

func (c *cache) lockPacks() func() {
	if !c.packsGate.TryLock() {
		if c.packsGateBlocked != nil {
			c.packsGateBlocked()
		}
		c.packsGate.Lock()
	}
	return c.packsGate.Unlock
}

func (c *cache) markUnready() {
	defer c.lockPacks()()
	c.health.Store(&Health{Repo: c.opts.Repo.String()})
}

func (c *cache) setListed(set *listedSet) {
	defer c.lockPacks()()
	c.listed.Store(set)
}

func (c *cache) servePacks(w http.ResponseWriter, r *http.Request) {
	if !c.narrowedAndReady() {
		http.Error(w, "the repository cache is not ready with its clone narrowed to its default branch", http.StatusServiceUnavailable)
		return
	}
	set := c.listed.Load()
	if set == nil {
		http.Error(w, "the repository cache has listed no complete set of packs in its bucket yet", http.StatusServiceUnavailable)
		return
	}
	objects, err := signedObjects(r.Context(), set)
	if err != nil {
		if r.Context().Err() == nil {
			c.opts.Log("sign the packs' addresses for " + r.RemoteAddr + ": " + oneLine(err))
		}
		http.Error(w, "the repository cache cannot sign its packs' addresses now", http.StatusServiceUnavailable)
		return
	}
	body, err := json.Marshal(packsAnswer{Bucket: c.opts.Bucket, Refs: set.refs, Objects: objects})
	if err != nil {
		c.opts.Log("encode the packs' answer for " + r.RemoteAddr + ": " + oneLine(err))
		http.Error(w, "the repository cache cannot encode its packs' answer", http.StatusInternalServerError)
		return
	}
	c.packsGate.RLock()
	defer c.packsGate.RUnlock()
	if !c.narrowedAndReady() {
		http.Error(w, "the repository cache went unready while it signed this answer; ask again", http.StatusServiceUnavailable)
		return
	}
	if c.listed.Load() != set {
		http.Error(w, "the repository cache listed another set of packs while it signed this answer; ask again", http.StatusServiceUnavailable)
		return
	}
	if c.packsChecked != nil {
		c.packsChecked()
	}
	answer := http.NewResponseController(w)
	if err := answer.SetWriteDeadline(time.Now().Add(c.packsWrite)); err != nil {
		c.opts.Log("bound the write of the packs' answer for " + r.RemoteAddr + ": " + oneLine(err))
		http.Error(w, "the repository cache cannot bound the write of its packs' answer", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, wrote := w.Write(body)
	if flushed := answer.Flush(); wrote == nil && flushed == nil {
		_ = answer.SetWriteDeadline(time.Time{})
	}
}

func (c *cache) narrowedAndReady() bool {
	health := c.health.Load()
	return health.Ready && health.DefaultBranchOnly
}

type packsAnswer struct {
	Bucket  string                 `json:"bucket"`
	Refs    json.RawMessage        `json:"refs"`
	Objects []workspace.PackObject `json:"objects"`
}

func signedObjects(ctx context.Context, set *listedSet) ([]workspace.PackObject, error) {
	objects := make([]workspace.PackObject, len(set.objects))
	group, signing := errgroup.WithContext(ctx)
	group.SetLimit(signConcurrency)
	for i, object := range set.objects {
		group.Go(func() error {
			address, err := set.store.sign(signing, object.name)
			if err != nil {
				return err
			}
			objects[i] = workspace.PackObject{Name: object.name, Size: object.local.Size, SHA256: object.local.SHA256, URL: address}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return objects, nil
}

func (c *cache) closeStore() {
	if c.store == nil {
		return
	}
	if err := c.store.close(); err != nil {
		c.opts.Log(fmt.Sprintf("close bucket %s: %s", c.opts.Bucket, oneLine(err)))
	}
}
