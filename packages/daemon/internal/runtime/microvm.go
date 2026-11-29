package runtime

// DefaultMicroVMRuntimeClass and DefaultMicroVMMemory are what a microVM pod, an issue's or the
// controller's, runs with where the deployment's runtime.kubernetes.sandbox.microvm block names no
// runtime_class or no default_memory: GKE Sandbox's own microVM RuntimeClass, and 256 MiB of guest
// memory, which the pod asks of its Kata hypervisor before its container's limit is added. The
// config loader settles a block to them (internal/config), its key table says them, and the pod
// renderer falls back to them where the block it is handed names none (internal/runtime/sandbox),
// so all three read one default.
const (
	DefaultMicroVMRuntimeClass = "microvm"
	DefaultMicroVMMemory       = 256
)
