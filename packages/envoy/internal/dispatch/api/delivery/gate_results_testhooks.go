//go:build testhooks

package delivery

type gateReaderTestHooks struct {
	faults map[string]error
}

func (h gateReaderTestHooks) runAfterRead(name string, err error) error {
	if err != nil {
		return err
	}
	return h.faults[name]
}
