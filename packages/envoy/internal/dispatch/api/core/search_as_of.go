package core

const SearchAsOfTextsOfProject = `
             and (case when $2 = '' then true
                       when v.kind = 'issue' then exists (select from public.issues named_issue where named_issue.key = v.id and named_issue.project_key = $2)
                       else v.issue_key is null or v.project_key = $2 end)`

const (
	SearchWordsMemory      = `set local work_mem = '64MB'`
	SearchWordsMemoryReset = `set local work_mem to default`
)

func SearchAsOfIssueOf(row string) string {
	return `
    cross join lateral (select (select k.issues from text_issues_by_key k) -> ` + row + `.issue_key as at_cut offset 0) held
    cross join lateral (select held.at_cut ->> 0 as project_key, held.at_cut ->> 1 as title, held.at_cut ->> 2 as status,
                               (held.at_cut ->> 3)::timestamptz as updated_at) i`
}
