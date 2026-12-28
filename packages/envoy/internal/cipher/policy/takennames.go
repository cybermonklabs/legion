package policy

import "cmp"

// SupersededBy is the superseded-by tag (TagSupersededBy) of the secret lk answers for, whether it is
// served, refused or waiting for its value, and "" for one that has none or is absent.
func (lk Lookup) SupersededBy() string { return cmp.Or(lk.Secret.SupersededBy, lk.supersededBy) }

// refuseTaken adds to refused what lost its name to a profile row of another credential, since the row
// has the name and its owner must be able to read why nothing else is served by it: each stored secret, by
// the secret's own id, and each entry of the profiles file whose source the policy store does not decide,
// by the entry's key. An entry that names its own secret is that secret, and is refused once. The
// profiles' apply does the same for a profile of the file (ReasonProfileNameTaken). The write path refuses
// a new row under either name; this is for a secret stored, or an entry written, after the row. A secret
// superseded by the row's credential has given its name up and is not refused, and a name the broker mints
// is the file's own to answer (Profiles.Mints).
func refuseTaken(refused map[string]Refusal, raw *Set, index *cedarIndex, file Profiles, prefix string) map[string]Refusal {
	for name, row := range index.profiles {
		if _, held := index.credentials[row.Credential]; !held || file.Mints(name) {
			continue
		}
		taken := Refusal{Reason: ReasonProfileNameTaken, Detail: "the profile " + name + " holds this name"}
		if stored, listed := raw.Secrets[name]; listed && name != row.Credential && stored.SupersededBy != row.Credential {
			taken.Owner = stored.Owner
			refused[prefix+slugOf(name)] = taken
		}
		if entry := file.Lookup(name); entry != nil && entry.Source != name {
			if _, decided := index.credentials[entry.Source]; !decided {
				taken.Owner = raw.Secrets[entry.Source].Owner
				refused[profileKey(name)] = taken
			}
		}
	}
	return refused
}
