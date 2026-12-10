package fake

import (
	"net/netip"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ScriptPodAt makes PodAt answer pod for addr, as the Sandbox runtime reads a running project's
// pod from its synced addresses: its uid, and the issue or controller whose claims can name it. A
// pod with an empty UID clears the address. Addresses not scripted belong to no pod. Both methods
// unmap IPv4-mapped addresses as the production adapter does.
func (r *Runtime) ScriptPodAt(addr netip.Addr, pod runtime.CallerPod) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pod.UID == "" {
		delete(r.podsAt, addr.Unmap())
		return
	}
	r.podsAt[addr.Unmap()] = pod
}

// PodAt is the pod ScriptPodAt placed at addr, and false where none was placed.
func (r *Runtime) PodAt(addr netip.Addr) (runtime.CallerPod, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pod, ok := r.podsAt[addr.Unmap()]
	return pod, ok
}
