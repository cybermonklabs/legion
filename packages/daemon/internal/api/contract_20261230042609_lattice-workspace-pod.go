package api

// 20261230042609 lattice-workspace-pod: an issue pod selected by
// runtime.kubernetes.sandbox.lattice.repositories uses a standalone Lattice workspace unless it
// keeps a microVM volume. The pod's workspace-init receives --lattice-server, the roles container
// receives LEGION_LATTICE_SERVER, and both mount the Lattice certificate authority and a projected
// token for Lattice. The new workspace-init argument requires an image that understands it. The
// image probe pairs the daemon and worker image by contract. Live pods keep their workspace mode,
// so the contract floor for running pods stays the same.
const latticeWorkspacePodContract = 20261230042609

func init() {
	registerEntry(contractEntry{id: latticeWorkspacePodContract, slug: "lattice-workspace-pod"})
}
