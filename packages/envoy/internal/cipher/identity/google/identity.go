package google

type ComputeEngine struct {
	Project    string
	Zone       string
	Instance   string
	InstanceID string
}

func (c ComputeEngine) Whole() bool {
	return c.Project != "" && c.Zone != "" && c.Instance != "" && c.InstanceID != ""
}

func (c ComputeEngine) Empty() bool {
	return c == ComputeEngine{}
}

type Identity struct {
	Account       string
	Subject       string
	EmailVerified bool
	Compute       ComputeEngine
}

func ReadIdentity(token map[string]any) Identity {
	identity := Identity{EmailVerified: isVerified(token["email_verified"])}
	identity.Account, _ = token["email"].(string)
	identity.Subject, _ = token["sub"].(string)
	google, _ := token["google"].(map[string]any)
	compute, _ := google["compute_engine"].(map[string]any)
	identity.Compute.Project, _ = compute["project_id"].(string)
	identity.Compute.Zone, _ = compute["zone"].(string)
	identity.Compute.Instance, _ = compute["instance_name"].(string)
	identity.Compute.InstanceID, _ = compute["instance_id"].(string)
	return identity
}

func isVerified(claim any) bool {
	switch value := claim.(type) {
	case bool:
		return value
	case string:
		return value == "true"
	}
	return false
}
