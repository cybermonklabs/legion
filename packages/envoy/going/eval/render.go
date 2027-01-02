package eval

func (s *Store) IssueChip(key string) (string, string, bool) {
	issue, found := s.Issues[key]
	return issue.Status, issue.Title, found
}

func (s *Store) DocumentName(owner, slug string) (string, bool) {
	for _, d := range s.Documents {
		if d.Slug == slug && (d.Issue == owner || (d.Issue == "" && d.Project == owner)) {
			return d.Name, true
		}
	}
	return "", false
}

func (s *Store) ItemText(kind, issue, id string) (string, bool) {
	switch kind {
	case "ask":
		ask, found := s.Asks[id]
		return ask.Question, found
	case "comment", "message":
		if comment, found := s.Comments[id]; found {
			return comment.Body, kind == "comment" || comment.Issue == issue
		}
		message, found := s.Messages[id]
		return message.Body, found && (kind == "comment" || message.Issue == issue)
	}
	return "", false
}

func (s *Seed) IssueChip(key string) (string, string, bool) {
	issue, found := s.Issue(key)
	return issue.Status, issue.Title, found
}

func (s *Seed) DocumentName(owner, slug string) (string, bool) {
	for _, a := range s.Artifacts {
		if a.Owner == owner && a.Slug == slug {
			return a.Name, true
		}
	}
	return "", false
}

func (s *Seed) ItemText(kind, issue, id string) (string, bool) {
	switch kind {
	case "ask":
		for _, a := range s.Asks {
			if ItemID("ask", a.ID) == id {
				return a.Question, true
			}
		}
	case "comment":
		for _, c := range s.Comments {
			if ItemID("comment", c.ID) == id {
				return c.Body, true
			}
		}
		for _, link := range s.Links {
			if c := relatesComment(link); link.Kind == LinkRelates && ItemID("comment", c.ID) == id {
				return c.Body, true
			}
		}
	case "message":
		for _, m := range s.Messages {
			if ItemID("message", m.ID) == id && m.Issue == issue {
				return m.Body, true
			}
		}
	}
	return "", false
}
