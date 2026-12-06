package fake

import "net/netip"

// ScriptPodAt makes PodAt answer pod for addr, as the Sandbox runtime reads a running project's
// pod from its synced addresses. An empty pod clears the address. Addresses not scripted belong
// to no pod. Both methods unmap IPv4-mapped addresses as the production adapter does.
func (r *Runtime) ScriptPodAt(addr netip.Addr, pod string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pod == "" {
		delete(r.podsAt, addr.Unmap())
		return
	}
	r.podsAt[addr.Unmap()] = pod
}

// PodAt is the uid of the pod ScriptPodAt placed at addr, and false where none was placed.
func (r *Runtime) PodAt(addr netip.Addr) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pod, ok := r.podsAt[addr.Unmap()]
	return pod, ok
}
