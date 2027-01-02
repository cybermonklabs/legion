import sys
sys.path.insert(0,'/legion/scratch/tmp/impl9')
from ed import F
D='internal/dispatch/docs/'
f=F(D+'block_index_writers_test.go')
f.sub('''	return writeDocumentThroughTheRequestPathAs(t, service, database, "", slug, markdown)
}

func writeDocumentThroughTheRequestPathAs(t *testing.T, service *Service, database *store.Store, id, slug, markdown string) string {
	t.Helper()
''','')
f.sub('''		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values (coalesce(nullif($3, '')::uuid, gen_random_uuid()), 'CORE-1',''','''		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ('CORE-1',''')
f.sub('`, slug, createdAt, id).Scan(&artifactID)','`, slug, createdAt).Scan(&artifactID)').save()
F(D+'store_writer_lock_steps_test.go').sub('writeDocumentThroughTheRequestPathAs(t, service, database, letteredDocumentID, ','writeDocumentThroughTheRequestPath(t, service, database, ').save()
F(D+'marks_test.go').sub('''	return newUnrecordedMarkServiceAs(t, "")
}

func newUnrecordedMarkServiceAs(t *testing.T, id string) (*Service, string, func(age time.Duration)) {
	t.Helper()
''','').sub('createIssueDocumentAs(t, database, 1, id, "")','createIssueDocument(t, database, 1, "")').save()
F('internal/dispatch/graphcensus/backfill_sessions_test.go').sub('\t"github.com/sjawhar/envoy/listenerwire/native"\n','').save()
F('internal/dispatch/api/tests/rest/item_row_owner_lock_test.go').sub('\t"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"\n','').save()
