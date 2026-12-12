package writerhold

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
)

// pdDriver is GKE's Compute Engine persistent disk CSI driver, whose volume handle names the disk
// (projects/<project>/zones/<zone>/disks/<name>, or regions/<region> for a regional disk).
const pdDriver = "pd.csi.storage.gke.io"

// DiskRef is the Compute Engine persistent disk a volume's CSI handle names: Zone for a zonal disk,
// Region for a regional one.
type DiskRef struct {
	Project, Zone, Region, Name string
}

func (d DiskRef) String() string {
	location := "zones/" + d.Zone
	if d.Region != "" {
		location = "regions/" + d.Region
	}
	return "projects/" + d.Project + "/" + location + "/disks/" + d.Name
}

// parseVolumeHandle is the disk a pd.csi.storage.gke.io volume handle names, or false for any
// other shape.
func parseVolumeHandle(handle string) (DiskRef, bool) {
	parts := strings.Split(handle, "/")
	if len(parts) != 6 || parts[0] != "projects" || parts[4] != "disks" || parts[1] == "" || parts[3] == "" || parts[5] == "" {
		return DiskRef{}, false
	}
	d := DiskRef{Project: parts[1], Name: parts[5]}
	switch parts[2] {
	case "zones":
		d.Zone = parts[3]
	case "regions":
		d.Region = parts[3]
	default:
		return DiskRef{}, false
	}
	return d, true
}

// Disks reads a persistent disk's numeric id, which Compute Engine gives each disk at its creation
// and never reuses: a disk deleted and made again under its old name, a restored one among them,
// has a new id, so the hold compares disks by id and never by name or handle.
type Disks interface {
	// DiskID is the disk's id as compute.disks.get (a zonal disk) or compute.regionDisks.get (a
	// regional one) answers it, and an error wrapping ErrDiskNotFound for the API's 404.
	DiskID(ctx context.Context, disk DiskRef) (uint64, error)
}

// DiskHost is the capability of a Host whose servers' stores are persistent disks with ids:
// KubeHub, whose Disks reads them (ComputeDisks in a real run). hub-restore records, compares and
// looks up each claim's disk by its id (Operator.disks), so on a Host that is not one, or whose
// PersistentDisks answers nil, each of those steps is UNKNOWN.
type DiskHost interface {
	PersistentDisks() Disks
}

// persistentDisks is host's persistent disks, and whether it has any (DiskHost).
func persistentDisks(host Host) (Disks, bool) {
	if d, ok := host.(DiskHost); ok {
		if disks := d.PersistentDisks(); disks != nil {
			return disks, true
		}
	}
	return nil, false
}

// ErrDiskNotFound is a disk read the Compute Engine API answers 404: no disk has that name.
var ErrDiskNotFound = errors.New("no disk of that name (404)")

// ComputeDisks is Disks on the Compute Engine API, with the operator's Google identity's
// compute.disks.get, which the deployment grants it.
type ComputeDisks struct {
	Service *compute.Service
}

func (c ComputeDisks) DiskID(ctx context.Context, disk DiskRef) (uint64, error) {
	var d *compute.Disk
	var err error
	if disk.Region != "" {
		d, err = c.Service.RegionDisks.Get(disk.Project, disk.Region, disk.Name).Context(ctx).Do()
	} else {
		d, err = c.Service.Disks.Get(disk.Project, disk.Zone, disk.Name).Context(ctx).Do()
	}
	var api *googleapi.Error
	switch {
	case errors.As(err, &api) && api.Code == http.StatusNotFound:
		return 0, fmt.Errorf("disk %s: %w: %v", disk, ErrDiskNotFound, err)
	case err != nil:
		return 0, err
	}
	return d.Id, nil
}

// ClaimBinding is one JetStream claim as the hold reads it: the volume (store) it is bound to and,
// on a DiskHost, that volume's disk with its numeric id; on any other Host, Disk and DiskID are
// empty, never a made-up id. Step 1 records Volume as step1_volume.<Claim> and DiskID as
// step1_disk_id.<Claim> (holdrecord.Step1); the proof requires the same again.
type ClaimBinding struct {
	Claim  string
	Volume string
	Disk   DiskRef
	// DiskID is the disk's numeric id, in decimal, as the hold's journal stores it.
	DiskID string
}

// ReadClaims is step 1's reading of the declared servers' JetStream claims, for the step-1 map:
// each server's claim, the store it is bound to and, on a DiskHost, that store's disk with its id,
// each read through host (storeBinding; KubeHub reads each claim and each volume by name, with the
// gets on persistentvolumeclaims and on persistentvolumes the deployment grants the operator, and
// each disk through its Disks). A claim the hold cannot read whole is UNKNOWN: `hold set` refuses a
// target it cannot read, so the map names every target.
func ReadClaims(ctx context.Context, host Host, r *Render) (map[string]ClaimBinding, error) {
	out := map[string]ClaimBinding{}
	for _, pod := range r.Servers {
		b, unbound, err := storeBinding(ctx, host, r, pod, StepPreflight)
		if err != nil {
			return nil, err
		}
		if unbound != "" {
			return nil, unknownf(StepPreflight, nil, "%s", unbound)
		}
		out[b.Claim] = b
	}
	return out, nil
}

// storeBinding is pod's store binding as host reads it now (Host.Store), with unbound, the finding
// that its claim is bound to no store of its own. A read that fails is UNKNOWN of step, and so is a
// binding that does not name pod's claim and the store it is bound to, or, on a host with
// persistent disks, that store's disk id: a binding the hold cannot read whole is never compared,
// so an empty one never reads as unchanged.
func storeBinding(ctx context.Context, host Host, r *Render, pod, step string) (ClaimBinding, string, error) {
	claim := r.Claim(pod)
	b, unbound, err := host.Store(ctx, r, pod, step)
	switch {
	case err != nil:
		return ClaimBinding{}, "", hostUnknown(step, err, "read claim %s", claim)
	case unbound != "":
		return b, unbound, nil
	}
	_, disks := persistentDisks(host)
	if b.Claim != claim || b.Volume == "" || (disks && b.DiskID == "") {
		return ClaimBinding{}, "", unknownf(step, nil, "the host read claim %s as claim %q on volume %q with disk id %q, not a whole store binding", claim, b.Claim, b.Volume, b.DiskID)
	}
	return b, "", nil
}

// ProveBinding is step 4's "It runs the checked binary and configuration" for one restarted
// server, read through host: varz is its /varz read after its restart, and want its claim's
// expected binding: step 1's, or, for a claim hub-restore restored, the one the prove expects
// (Volume "" compares the disk alone). Each is a finding it names:
//
//   - each of host's findings on the running process (Host.Verify; for KubeHub, read from the hub's
//     own records with the gets the deployment grants the operator, the ConfigMap, the StatefulSet
//     and the pod): the ConfigMap's resourceVersion or content changed since step 1; the
//     StatefulSet's status.updateRevision changed since step 1, or the pod's
//     controller-revision-hash is not it, so the pod does not run the checked template (its args
//     and env sources); the pod's nats container's imageID is not the pinned digest;
//   - /varz version is not the pinned tag's;
//   - /varz config_digest is not the reader's digest of the render for that pod, where every
//     variable the render references resolves from the pod spec (a server in r.Unresolved skips
//     this one comparison, for the reason Unresolved names);
//   - the claim is bound to another volume, or its disk's id is not want's (storeBinding).
//
// A read that fails, a pod with no running nats image yet, a store binding the host cannot read
// whole, or a want that is no binding of the pod's claim, is UNKNOWN.
func (r *Render) ProveBinding(ctx context.Context, host Host, pod string, varz Varz, want ClaimBinding) error {
	if claim := r.Claim(pod); want.Claim != claim {
		return unknownf(StepProof, nil, "claim %s has no step-1 binding to hold pod %s's store to", claim, pod)
	}
	f, err := host.Verify(ctx, r, pod)
	if err != nil {
		return hostUnknown(StepProof, err, "read pod %s's running binary and configuration", pod)
	}
	if varz.Version != r.Image.Version {
		f = append(f, fmt.Sprintf("pod %s's server reports version %q, not %s of the pinned tag %s", pod, varz.Version, r.Image.Version, r.Image.Tag))
	}
	if digest, ok := r.Digests[pod]; ok && varz.ConfigDigest != digest {
		f = append(f, fmt.Sprintf("pod %s's server reports config_digest %q, not %s, the checked render's as that pod reads it", pod, varz.ConfigDigest, digest))
	}
	b, unbound, err := storeBinding(ctx, host, r, pod, StepProof)
	if err != nil {
		return err
	}
	switch {
	case unbound != "":
		f = append(f, unbound)
	case want.Volume != "" && b.Volume != want.Volume:
		f = append(f, fmt.Sprintf("claim %s is bound to volume %s, not %s", b.Claim, b.Volume, want.Volume))
	case b.DiskID != want.DiskID:
		f = append(f, fmt.Sprintf("claim %s's disk %s has id %s, not %s", b.Claim, b.Disk, b.DiskID, want.DiskID))
	}
	if len(f) > 0 {
		return refusef(StepProof, "%s", strings.Join(f, "; "))
	}
	return nil
}

// CheckReload stops the hold, at step, when pod's server read config_digest at after other than
// at before while it kept its server_id: the same process took another configuration, as a reload
// leaves it, and the configuration the hold proved is no longer the one it runs. A new server_id
// is a new process, which the proof reads afresh, so it passes here.
func CheckReload(step, pod string, before, after Varz) error {
	if before.ServerID == after.ServerID && before.ConfigDigest != after.ConfigDigest {
		return refusef(step, "pod %s's server %s reloaded its configuration: config_digest %s became %s with the same server_id", pod, after.ServerID, before.ConfigDigest, after.ConfigDigest)
	}
	return nil
}
