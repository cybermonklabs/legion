//go:build natslive

package bus

// The natslive build reaches its containers at the host DOCKER_HOST names, which takes the
// machine's resolver (keepMachineResolver). init runs before TestMain.
func init() { keepMachineResolver = true }
