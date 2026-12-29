package jobspec

import "fmt"

// DiskProfile sets a builder's disk request and limit for a particular placement.
// RequiredBytes covers the working set and reserve. AvailableBytes is a measured
// lower bound on the capacity of the admitted placement.
type DiskProfile struct {
	Version        int    `json:"version"`
	RepositoryID   int64  `json:"repositoryId"`
	EngineHash     string `json:"engineHash"`
	Mode           Kind   `json:"mode"`
	ComputeClass   string `json:"computeClass"`
	RequestBytes   int64  `json:"requestBytes"`
	LimitBytes     int64  `json:"limitBytes"`
	RequiredBytes  int64  `json:"requiredBytes"`
	AvailableBytes int64  `json:"availableBytes"`
}

func (p DiskProfile) validate(mode Kind, computeClass string, repositoryID int64, engineHash string) error {
	switch {
	case p.Version != 1:
		return fmt.Errorf("disk profile version must be 1, got %d", p.Version)
	case p.RepositoryID <= 0 || p.RepositoryID != repositoryID:
		return fmt.Errorf("disk profile and request must share a positive repositoryId, got profile %d and request %d", p.RepositoryID, repositoryID)
	case p.EngineHash == "" || p.EngineHash != engineHash:
		return fmt.Errorf("disk profile engineHash %q must match a nonempty request engine.hash %q", p.EngineHash, engineHash)
	case p.Mode != mode:
		return fmt.Errorf("disk profile mode %q does not match builder mode %q", p.Mode, mode)
	case p.ComputeClass != computeClass:
		return fmt.Errorf("disk profile computeClass %q does not match builder compute class %q", p.ComputeClass, computeClass)
	case p.RequiredBytes <= 0 || p.RequiredBytes > p.RequestBytes || p.RequestBytes > p.LimitBytes || p.LimitBytes > p.AvailableBytes:
		return fmt.Errorf("disk profile must satisfy 0 < requiredBytes <= requestBytes <= limitBytes <= availableBytes, got %d, %d, %d, %d", p.RequiredBytes, p.RequestBytes, p.LimitBytes, p.AvailableBytes)
	}
	return nil
}
