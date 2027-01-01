//go:build !testhooks

package delivery

type gateReaderTestHooks struct{}

func (gateReaderTestHooks) runAfterRead(_ string, err error) error { return err }
