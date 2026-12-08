package audit

import "reflect"

// evidenceClasses is the reviewed route classification consumed by audit-evidence project.
// Revisions use policy-head's identity format; scopes bind names to fingerprints, allow rows,
// permissions and, for an empty fingerprint, store value versions. Sources list the operations
// the reserved-route probe drives; the projector checks their form, not their class.
// All objects are read by the strict evidence decoder. The projector compares the broker's own
// strings and computes no digest of them.
type evidenceClasses struct {
	Version   int            `json:"version" form:"version"`
	Revisions []headIdentity `json:"revisions"`
	Scopes    []classScope   `json:"scopes"`
	Sources   []classSource  `json:"sources"`
}

// classScope is the classification of one name: a source or a profile.
type classScope struct {
	Name string `json:"name" form:"policy-name"`
	// Fingerprints is each policy.Secret.ProfileDigest of the name the file classifies.
	Fingerprints []string `json:"fingerprints" form:"hex64"`
	// Allow is each row of the name's allow the file classifies, each class covering every route
	// the row admits.
	Allow       []classRow        `json:"allow"`
	Permissions []classPermission `json:"permissions"`
	// ValueVersions is, for a name served with an empty fingerprint, each store version of its
	// value the file classifies; its permissions are those of the values.
	ValueVersions []string `json:"value_versions,omitempty" form:"value-version"`
}

// classRow is one allow row of a name as its profile states it, and its class.
type classRow struct {
	Method     string `json:"method" form:"allow-method"`
	Host       string `json:"host,omitempty" form:"allow-host"`
	PathPrefix string `json:"pathPrefix" form:"path-prefix"`
	Class      string `json:"class" form:"class"`
	Link       string `json:"link" form:"link"`
}

// classPermission is one permission a name's value holds, and its class.
type classPermission struct {
	Name  string `json:"name" form:"permission"`
	Class string `json:"class" form:"class"`
	Link  string `json:"link" form:"link"`
}

// classSource is a source and the operations of it that the root's R7 reserves.
type classSource struct {
	Name     string          `json:"name" form:"policy-name"`
	Reserved []classReserved `json:"reserved"`
}

// classReserved is one reserved operation of a source, of a kind a to d.
type classReserved struct {
	Method string `json:"method" form:"allow-method"`
	Host   string `json:"host" form:"allow-host"`
	Path   string `json:"path" form:"path-prefix"`
	Kind   string `json:"kind" form:"reserved-kind"`
	Link   string `json:"link" form:"link"`
}

// ClassNone is the class of a row or a permission that reaches no reserved kind; every other
// class is a reserved kind of the root's R7, a to d.
const ClassNone = "none"

// reservedKinds are the root's R7 reserved kinds, a to d.
var reservedKinds = []string{"a", "b", "c", "d"}

var classesSchema = compileEvidence(reflect.TypeFor[evidenceClasses]())

// Each revision, name and source is classified once, so a record has one entry to equal.
func (c evidenceClasses) checkEvidence() string {
	revisions := make(map[string]bool, len(c.Revisions))
	for _, revision := range c.Revisions {
		if revisions[revision.Revision] {
			return "revision repeated"
		}
		revisions[revision.Revision] = true
	}
	scopes := make(map[string]bool, len(c.Scopes))
	for _, scope := range c.Scopes {
		if scopes[scope.Name] {
			return "name repeated"
		}
		scopes[scope.Name] = true
	}
	sources := make(map[string]bool, len(c.Sources))
	for _, source := range c.Sources {
		if sources[source.Name] {
			return "source repeated"
		}
		sources[source.Name] = true
	}
	return ""
}

// A scope classifies each allow row once: a call's row is matched by its method, host and prefix
// as the profile states them, so two entries of one tuple would give it two classes. Repeated
// permissions give no such choice, since a release is held to every permission of its scope.
func (s classScope) checkEvidence() string {
	rows := make(map[[3]string]bool, len(s.Allow))
	for _, row := range s.Allow {
		tuple := [3]string{row.Method, row.Host, row.PathPrefix}
		if rows[tuple] {
			return "allow row repeated"
		}
		rows[tuple] = true
	}
	return ""
}

// readEvidenceClasses reads the classification file's bytes, all of it in its form, or the
// *EvidenceFormError of its first member outside it.
func readEvidenceClasses(data []byte) (*evidenceClasses, *EvidenceFormError) {
	var classes evidenceClasses
	if err := decodeEvidenceObject(data, classesSchema, &classes, "classification", ""); err != nil {
		return nil, err
	}
	return &classes, nil
}

// identity is the content of a classified revision, the six members a record's policy holds.
func (h headIdentity) identity() PolicyIdentity {
	return PolicyIdentity{Revision: h.Revision, SnapshotDigest: h.SnapshotDigest, ProfileGeneration: h.ProfileGeneration,
		ProfileFileDigest: h.ProfileFileDigest, ConfigurationDigest: h.ConfigurationDigest, DescriptorVersion: h.DescriptorVersion}
}
