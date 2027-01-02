unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; B=$(cat /legion/scratch/tmp/fd/fin11); P=packages/envoy/internal/dispatch/store
mkdir -p /legion/scratch/tmp/fd/w2/gen; cd /legion/scratch/tmp/fd/w2/gen
git --git-dir=$G archive $B $P | tar -x --strip-components=5 --wildcards '*/row_security*.go' '*/store/*drop*_test.go' '*/store/check_maintenance_request_test.go' '*/store/migration*_test.go' '*/store/session_tuples*_test.go' '*/store/testdata/lock_form_migrations.txt' '*/store/testdata/*.up.sql'
ls | wc -l; ls | head -3; grep -nE 'RowSecurityClasses\b' row_security*.go | grep -vE '_test.go|^row_security_classes' | cut -c1-200
