//go:build testhooks

package goingkit

import "context"

func (d *Decider) Model() string {
	return d.ModelForAPI.ID
}

func (d *Decider) Reachable(ctx context.Context) bool {
	_, err := d.ModelForAPI.Endpoint.Token(ctx)
	return err == nil
}
