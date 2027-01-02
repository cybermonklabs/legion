package issuekit

const AssigneeQuery = `select assignee from issues where key = $1`
