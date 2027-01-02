package exchange

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

const jobPublic = oauthwire.ProjectScopePublic

var jobProjectsRule = fmt.Sprintf("a job entry's projects are one project key, or %s followed by ,<key> for each of at most %d private projects", jobPublic, oauthwire.MaxProjects)

type JobProjects struct {
	scope    ProjectScope
	projects string
}

func ParseJobProjects(text string) (JobProjects, error) {
	if text == "" {
		return JobProjects{}, fmt.Errorf("no project is named; %s", jobProjectsRule)
	}
	keys := strings.Split(text, ",")
	public := keys[0] == jobPublic
	if public {
		keys = keys[1:]
	}
	for _, key := range keys {
		switch {
		case key == "":
			return JobProjects{}, fmt.Errorf("an empty key is named; %s", jobProjectsRule)
		case key == jobPublic && public:
			return JobProjects{}, fmt.Errorf("%s is named twice, and it is no project key; %s", jobPublic, jobProjectsRule)
		case key == jobPublic:
			return JobProjects{}, fmt.Errorf("%s comes first, and %q names it after %s; %s", jobPublic, text, keys[0], jobProjectsRule)
		}
	}
	if !public && len(keys) > 1 {
		return JobProjects{}, fmt.Errorf("%d projects are named without %s first; %s", len(keys), jobPublic, jobProjectsRule)
	}
	if len(keys) > oauthwire.MaxProjects {
		return JobProjects{}, fmt.Errorf("%d private projects are named, and %s names at most %d", len(keys), jobPublic, oauthwire.MaxProjects)
	}
	slices.Sort(keys)
	for i := 1; i < len(keys); i++ {
		if keys[i] == keys[i-1] {
			return JobProjects{}, fmt.Errorf("%s is named twice, and the list names each private project once", keys[i])
		}
	}
	if err := oauthwire.ValidProjects(keys); err != nil {
		return JobProjects{}, err
	}
	if !public {
		return JobProjects{scope: ProjectScopeNamed, projects: keys[0]}, nil
	}
	return JobProjects{scope: ProjectScopePublic, projects: oauthwire.JoinProjects(keys)}, nil
}

func (j JobProjects) Scope() ProjectScope { return j.scope }

func (j JobProjects) Projects() []string {
	if j.projects == "" {
		return nil
	}
	return strings.Fields(j.projects)
}

func (j JobProjects) String() string {
	if j.scope != ProjectScopePublic {
		return j.projects
	}
	if j.projects == "" {
		return jobPublic
	}
	return jobPublic + "," + strings.ReplaceAll(j.projects, " ", ",")
}

func (j JobProjects) Listed() bool { return j.scope != ProjectScopeUnset }

type JobEntry struct {
	Account       string
	Job           JobProjects
	Session, Text string
	IssuerNames   []string
}

func ParseJobEntries(setting, value, form string, accountRefusal func(setting, text, account string) error) ([]JobEntry, error) {
	return ParseJobEntriesSplitBy(setting, value, accountRefusal,
		func(text string) ([]string, []string, bool) {
			fields, ok := EntryFields(text, 3)
			return fields, nil, ok
		},
		func(text string) error {
			return fmt.Errorf("%s must be %s entries, the session everything after the second =, got %q", setting, form, text)
		})
}

func ParseJobEntriesSplitBy(setting, value string, accountRefusal func(setting, text, account string) error, split func(text string) (fields, names []string, ok bool), notOfForm func(text string) error) ([]JobEntry, error) {
	var entries []JobEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		fields, names, ok := split(text)
		if !ok || fields[0] == "" {
			return nil, notOfForm(text)
		}
		account := fields[0]
		if err := accountRefusal(setting, text, account); err != nil {
			return nil, err
		}
		job, err := ParseSettingJobProjects(setting, text, fields[1])
		if err != nil {
			return nil, err
		}
		if seen[account] {
			return nil, fmt.Errorf("%s names the service account %s twice, got %q again; one account writes as one identity, so name it once", setting, account, text)
		}
		seen[account] = true
		entries = append(entries, JobEntry{Account: account, Job: job, Session: fields[2], Text: text, IssuerNames: names})
	}
	return entries, nil
}

func ParseSettingJobProjects(setting, text, projects string) (JobProjects, error) {
	job, err := ParseJobProjects(projects)
	if err != nil {
		return JobProjects{}, fmt.Errorf("%s names projects no job entry may name, got %q: %w", setting, text, err)
	}
	return job, nil
}
