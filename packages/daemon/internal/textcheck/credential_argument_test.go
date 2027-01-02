package textcheck

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var credentialHeader = regexp.MustCompile(`(?i)(?:^|[^\w-])(?:-H|--header|--proxy-header)(?:=|\s*)\\?["']?(?:(?:(?:proxy-)?authorization:\s*(?:bearer|token|basic)\s+|[\w-]*(?:api-key|-token)\s*:\s*)(?:\\?["'])*\\?[$<]|\\?\$\{?\w*(?:auth|token|bearer|credential|placeholder|password|passwd|secret|key))`)

const actionsCredential = `\$\{\{\s*(?:github\.token|secrets\.\w+)\s*\}\}`

var workflowCredential = regexp.MustCompile(`(?:\brun:\s(?:.*[^:=\s])?\s+["']?|(?:^|[^:=\s])\s+["'])` + actionsCredential)

var credentialFlag = regexp.MustCompile(`(?:^|[^\w-])(-u|--user|-U|--proxy-user|-d|--data|--data-binary|--data-raw|--data-urlencode|--data-ascii|--json|--post-data|-F|--form|--form-string|--url-query|--variable|--token|--oauth2-bearer|--pass|--proxy-pass|--tlspassword|--proxy-tlspassword|--ftp-account|-E|--cert|--proxy-cert|-b|--cookie|-x|--proxy|--preproxy|--proxy1\.0|--socks4|--socks4a|--socks5|--socks5-hostname|-H|--header|--proxy-header)(?:=|[ \t]+)`)

var curlCommand = regexp.MustCompile(`(?:^|[^\w-])curl(?:\s|$)`)

var passwordWord = regexp.MustCompile(`(?i):\\?["']?(?:\\?\$\{?\w|\\?\$\(\s*(?:cat\s|<)|<|` + actionsCredential + `|\$\{\{$)|\$\{?\w*(?:token|credentials?)\b`)

var tokenWord = regexp.MustCompile(`(?i)token\\?["']?\s*[=:]\s*\\?["']?\\?[$<]|\$\{?\w*token\b|\$\(\s*(?:cat\s|<)[^)]*token`)

var cookieWord = regexp.MustCompile(`(?i)(?:^|[\s;"'])[\w.-]*(?:session|sid|auth|token|secret|jwt)[\w.-]*\s*=\s*\\?["']?\\?[$<]`)

var tokenValue = regexp.MustCompile(`^\\?["']?(?:\\?\$\{?!?\w+\}?|\\?\$\([^)]*\)|<[^>]+>|` + actionsCredential + `)\\?["']?(?:[\s;|&)]|$)`)

var urlUserinfo = regexp.MustCompile(`://[^\s/@"']*:(?:\\?\$\{?\w+\}?|\\?\$\([^)]*\)|<[^>]*>)[^\s/@"']*@`)

var proxyUserinfo = regexp.MustCompile(`(?:://)?[^\s/@"']*:(?:\\?\$\{?\w+\}?|\\?\$\([^)]*\)|<[^>]*>)[^\s/@"']*@`)

var proxyVariable = regexp.MustCompile(`\$(?:\{(HTTPS_PROXY|https_proxy|HTTP_PROXY|http_proxy|ALL_PROXY|all_proxy)((?:[^\w}][^}]*)?)\}|(?:HTTPS_PROXY|https_proxy|HTTP_PROXY|http_proxy|ALL_PROXY|all_proxy)\b)`)

func proxyPassword(word string) bool {
	for _, m := range proxyVariable.FindAllStringSubmatch(word, -1) {
		if m[2] != "#*@" && m[2] != "##*@" {
			return true
		}
	}
	return false
}

var (
	gitConfigFlag    = regexp.MustCompile(`(?:^|[^\w-])-c[ \t]+`)
	gitProxySetting  = regexp.MustCompile(`^(\\?["']?)(?i:https?(?:\.[^=\s"']+)?\.proxy)=(.*)$`)
	gitConfigCommand = regexp.MustCompile(`(?:^|[^\w-])git\s+(?:-C\s+\S+\s+)?config\s+(?:(?:--(?:global|local|system|worktree|add|replace-all)|set|-f\s+\S+|--file(?:=\S+|\s+\S+))\s+)*\\?["']?(?i:https?(?:\.[^=\s"']+)?\.proxy)\\?["']?\s+`)
)

func proxyCarries(word string, h held) bool {
	return proxyUserinfo.MatchString(word) || h.expands(word) || proxyPassword(word)
}

var shellAssignment = regexp.MustCompile(`^\s*(?:(?:local|export|readonly|declare(?:\s+-\w+)*)\s+)?([A-Za-z_]\w*)=(.*)$`)

var shellFunction = regexp.MustCompile(`^\s*(?:function\s+)?([A-Za-z_][\w-]*)\s*\(\)\s*\{(.*)$`)

var credentialSource = regexp.MustCompile(`(?i)\$\(\s*(?:cat\s|<)[^)]*(?:token|password|passwd|secret|credential|placeholder)|\bjq\b.*\.(?:\w*(?:token|password|passwd|secret|credential|placeholder)|values?\b)`)

var credentialPrint = regexp.MustCompile(`(?i)\bprintf\s+(?:'[^']*|"[^"]*)://[^\s/@"']*:%s@|(?:^|[\s;{|&])cat\s+[^|;&]*(?:token|password|passwd|secret|credential)`)

var (
	substitutionOf = regexp.MustCompile(`^\\?["']?\\?\$\(\s*([\w-]+)`)
	expansionOf    = regexp.MustCompile(`^\\?["']?\\?\$\{?(\w+)\}?\\?["']?$`)
)

type held map[string]bool

func heldCredentials(lines []string) held {
	h := held{}
	function := ""
	var assignments [][2]string
	for _, line := range lines {
		if strings.IndexByte(line, '=') >= 0 {
			if m := shellAssignment.FindStringSubmatch(line); m != nil {
				assignments = append(assignments, [2]string{m[1], shellWord(m[2])})
			}
		}
		if strings.Contains(line, "()") {
			if m := shellFunction.FindStringSubmatch(line); m != nil {
				if credentialPrint.MatchString(m[2]) {
					h[m[1]] = true
				}
				function = m[1]
				if strings.HasSuffix(strings.TrimSpace(m[2]), "}") {
					function = ""
				}
				continue
			}
		}
		if function == "" {
			continue
		}
		if strings.TrimRight(strings.TrimSpace(line), ";") == "}" {
			function = ""
		} else if credentialPrint.MatchString(line) {
			h[function] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for _, assignment := range assignments {
			name, value := assignment[0], assignment[1]
			if h[name] {
				continue
			}
			if credentialSource.MatchString(value) || h.expands(value) || proxyPassword(value) {
				h[name] = true
				grew = true
			}
		}
	}
	return h
}

func (h held) expands(word string) bool {
	if m := expansionOf.FindStringSubmatch(word); m != nil && h[m[1]] {
		return true
	}
	m := substitutionOf.FindStringSubmatch(word)
	return m != nil && h[m[1]]
}

func shellWord(s string) string {
	var open []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		inner := byte(0)
		if len(open) > 0 {
			inner = open[len(open)-1]
		}
		switch inner {
		case '\'':
			if c == '\'' {
				open = open[:len(open)-1]
			}
			continue
		case '"':
			switch {
			case c == '\\':
				i++
			case c == '"':
				open = open[:len(open)-1]
			case c == '$' && i+1 < len(s) && s[i+1] == '(':
				open = append(open, '(')
				i++
			}
			continue
		}
		switch {
		case c == '\\':
			i++
		case c == '\'' || c == '"':
			open = append(open, c)
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			open = append(open, '(')
			i++
		case c == '(' && inner == '(':
			open = append(open, '(')
		case c == ')' && inner == '(':
			open = open[:len(open)-1]
		case inner == 0 && strings.IndexByte(" \t|;&<>)", c) >= 0:
			return s[:i]
		}
	}
	return s
}

func mayGiveArgument(line string) bool {
	if strings.Contains(line, "${{") || strings.Contains(line, "curl") ||
		strings.Contains(line, "git") && strings.Contains(line, "config") {
		return true
	}
	for i := strings.IndexByte(line, '-'); i >= 0 && i+1 < len(line); {
		if strings.IndexByte("-bcdhuxEFHU", line[i+1]) >= 0 && (i == 0 || !wordOrDash(line[i-1])) {
			return true
		}
		next := strings.IndexByte(line[i+1:], '-')
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return false
}

func wordOrDash(c byte) bool {
	return c == '-' || c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func credentialArgument(line string, h held) bool {
	if !mayGiveArgument(line) {
		return false
	}
	if credentialHeader.MatchString(line) || workflowCredential.MatchString(line) {
		return true
	}
	curl := curlCommand.MatchString(line)
	if curl && urlUserinfo.MatchString(line) {
		return true
	}
	for _, at := range credentialFlag.FindAllStringSubmatchIndex(line, -1) {
		word := shellWord(line[at[1]:])
		var carries bool
		switch flag := line[at[2]:at[3]]; flag {
		case "-u", "--user", "-U", "--proxy-user":
			carries = passwordWord.MatchString(word) || h.expands(word)
		case "-E":
			carries = curl && passwordWord.MatchString(word)
		case "--cert", "--proxy-cert":
			carries = passwordWord.MatchString(word)
		case "--token", "--oauth2-bearer", "--pass", "--proxy-pass", "--tlspassword", "--proxy-tlspassword", "--ftp-account":
			carries = tokenValue.MatchString(line[at[1]:])
		case "-b":
			carries = curl && (cookieWord.MatchString(word) || tokenWord.MatchString(word) || h.expands(word))
		case "--cookie":
			carries = cookieWord.MatchString(word) || tokenWord.MatchString(word) || h.expands(word)
		case "-x", "--proxy", "--preproxy", "--proxy1.0", "--socks4", "--socks4a", "--socks5", "--socks5-hostname":
			carries = proxyCarries(word, h)
		case "-H", "--header", "--proxy-header":
			carries = h.expands(word)
		default:
			carries = tokenWord.MatchString(word) || h.expands(word)
		}
		if carries {
			return true
		}
	}
	for _, at := range gitConfigFlag.FindAllStringIndex(line, -1) {
		if m := gitProxySetting.FindStringSubmatch(shellWord(line[at[1]:])); m != nil && proxyCarries(m[1]+m[2], h) {
			return true
		}
	}
	for _, at := range gitConfigCommand.FindAllStringIndex(line, -1) {
		word := shellWord(line[at[1]:])
		if proxyCarries(word, h) {
			return true
		}
	}
	return false
}

func credentialLines(body string) []int {
	lines := strings.Split(body, "\n")
	var h held
	var found []int
	for i, line := range lines {
		if !mayGiveArgument(line) {
			continue
		}
		if h == nil {
			h = heldCredentials(lines)
		}
		if credentialArgument(line, h) {
			found = append(found, i+1)
		}
	}
	return found
}

const credentialCheckSelf = "packages/daemon/internal/textcheck/credential_argument_test.go"

func credentialTextFiles(t *testing.T, root string) []string {
	t.Helper()
	var listed []string
	if underBazel() {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, path)
			listed = append(listed, filepath.ToSlash(rel))
			return err
		})
		if err != nil {
			t.Fatalf("list the files of the test's runfiles: %v", err)
		}
	} else {
		out, err := exec.CommandContext(testwait.Context(t), "git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
		if err != nil {
			t.Fatalf("list the repository's files with git ls-files: %v", err)
		}
		listed = strings.Split(string(out), "\x00")
	}
	var files []string
	for _, rel := range listed {
		if rel == "" || rel == credentialCheckSelf {
			continue
		}
		files = append(files, rel)
	}
	return files
}

func underBazel() bool { return os.Getenv("TEST_SRCDIR") != "" }

type credentialFileScan struct {
	read     bool
	offences []string
	failure  string
}

func scanCredentialFile(root, rel string) credentialFileScan {
	path := filepath.Join(root, filepath.FromSlash(rel))
	stat := os.Lstat
	if underBazel() {
		stat = os.Stat
	}
	info, err := stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return credentialFileScan{}
	}
	if err != nil {
		return credentialFileScan{failure: "stat " + rel + ": " + err.Error()}
	}
	if !info.Mode().IsRegular() {
		return credentialFileScan{}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return credentialFileScan{failure: "read " + rel + ": " + err.Error()}
	}
	if bytes.IndexByte(body[:min(len(body), 8000)], 0) >= 0 {
		return credentialFileScan{}
	}
	scan := credentialFileScan{read: true}
	for _, number := range credentialLines(string(body)) {
		scan.offences = append(scan.offences, rel+":"+strconv.Itoa(number))
	}
	return scan
}

// TestNoTextGivesACredentialAsACommandArgument reads every text file of the repository, since a
// role copies the commands its texts give it. A credential given to a command as an argument, such
// as a bearer in `curl -H "Authorization: Bearer $token"`, a password in `-u "$user:$token"` or in
// a proxy URL, or a token in a body, is in that process's command line, which every process of
// the pod or machine reads in /proc for as long as the call runs. The safe forms send it on
// standard input or from a file: `printf 'Authorization: Bearer %s' "$token" | curl -H @- …`,
// `-H @<(printf …)`, `--data @-`, or a curl config on standard input or a `<(printf …)` path.
func TestNoTextGivesACredentialAsACommandArgument(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	files := credentialTextFiles(t, root)
	scans := make([]credentialFileScan, len(files))
	var next atomic.Int64
	var readers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		readers.Go(func() {
			for i := int(next.Add(1) - 1); i < len(files); i = int(next.Add(1) - 1) {
				scans[i] = scanCredentialFile(root, files[i])
			}
		})
	}
	testwait.Returns(t, "the readers to scan every text file of the repository", readers.Wait)
	var offences []string
	read := map[string]int{}
	for i, scan := range scans {
		if scan.failure != "" {
			t.Fatal(scan.failure)
		}
		if scan.read {
			top, _, _ := strings.Cut(files[i], "/")
			read[top]++
		}
		offences = append(offences, scan.offences...)
	}
	for _, top := range []string{".github", "docs", "packages", "scripts", "skills"} {
		if read[top] == 0 {
			t.Fatalf("read no text file under %s, so this check saw none of it", top)
		}
	}
	if len(offences) > 0 {
		t.Fatalf("%d lines give a command a credential as an argument, where every process of the pod reads it (file:line):\n\t%s\n"+
			"send it on standard input or from a file instead: printf 'Authorization: Bearer %%s' \"$token\" | curl -H @- …, "+
			"--data @-, or a curl config on standard input or a <(printf …) path (-K -)",
			len(offences), strings.Join(offences, "\n\t"))
	}
}

func TestTheCredentialMatcherCatchesEachSpellingAndPassesAnInputCurlReads(t *testing.T) {
	for _, line := range []string{
		`curl -sf -H "Authorization: Bearer $(cat "$DISPATCH_TOKEN_FILE")" "$DISPATCH_URL/api/v1/whoami"`,
		`  -H "Authorization: Bearer $token" "$@" "$url") || status=000`,
		`curl -fsS -H "Authorization: Bearer ${agent_token}" "$url"`,
		`curl -H 'Authorization: Bearer '"$TOKEN" "$url"`,
		`curl --header="Authorization: Bearer $TOKEN" "$url"`,
		`curl -H"authorization: bearer $TOKEN" "$url"`,
		`curl -fsS -H "Authorization: Bearer \$$name" $AIRLOCK_S_URL/ok >curl.out`,
		`say "post=\$(curl -sS -H \"Authorization: Bearer \$P\" $AIRLOCK_S_URL/read)"`,
		`credential=(-H "Authorization: Bearer $agent_token")`,
		`	answer=$(curl -fsS --max-time 300 -X POST -H "Authorization: Bearer $token" \`,
		`With ENVOY_API_TOKEN set, add -H "Authorization: Bearer <token>".`,
		`curl -H "Authorization: token $GITHUB_TOKEN" https://api.github.com/user`,
		`curl -fsS -u "$GITHUB_ACTOR:$GITHUB_TOKEN" "$url"`,
		`[ -z "$credential" ] || authentication=(-u "$credential")`,
		`curl --user="ada:<password>" "$url"`,
		`curl -u "ada:$(cat "$PASSWORD_FILE")" "$url"`,
		`curl -s -H @- -d "token=<access token>" "$AGENT_SECRETS_URL/v1/oauth/introspect"`,
		`curl --data-urlencode "token=$TOKEN" "$url"`,
		`curl -X POST -d "{\"pod_token\": \"$(cat "$DEV_BROKER_DIR/pod-token")\", \"session\": \"s\"}" "$url"`,
		`curl --data "{\"token\":\"$t\"}" "$url"`,
		`curl -d "$(jq -nc --arg t "$TOKEN" '{token: $t}')" "$url"`,
		`curl -F "token=${upload_token}" "$url"`,
		`--data-urlencode "printed=$(field printed)" --data-urlencode "token=$(field token)" \`,
		`  -d "{\"pod_token\": \"$(cat "$POD_TOKEN_FILE")\", \"session\": \"$EXCHANGE_SESSION\"}" >/dev/null; then`,
		`kubectl config set-credentials legion-daemon --kubeconfig "$kubeconfig" --token "$token"`,
		`gh auth login --token=$GH_TOKEN`,
		`kubectl --token "$(cat "$token_file")" get pods`,
		`kubectl --token ${!name} get pods`,
		`  --token "$model_token" --refusal "${workdir}/model-refusal" --status "$model_status" \`,
		`run_search.py --url http://127.0.0.1:8799 --token <bearer> --out out.jsonl`,
		`curl -H "Authorization: Basic $(printf '%s:%s' "$user" "$password" | base64)" "$url"`,
		`curl --oauth2-bearer "$TOKEN" "$url"`,
		`curl --oauth2-bearer=$(cat "$token_file") "$url"`,
		`curl -H "X-Api-Key: $ANTHROPIC_API_KEY" "$url"`,
		`curl -H "x-goog-api-key: ${key}" "$url"`,
		`curl -H "X-Auth-Token: <token>" "$url"`,
		`curl -sf -m 5 -H "X-aws-ec2-metadata-token: $imds" http://169.254.169.254/latest/meta-data/local-ipv4`,
		`curl -H "$auth_header" "$url"`,
		`curl --header "${AUTHORIZATION}" "$url"`,
		`		--header "$PLACEHOLDER" --rate 50 --seconds 600 --out "$WORK_DIR/k9/load.json" \`,
		`		--ca "$AIRLOCK_CA_CERT_FILE" --header "$PLACEHOLDER" --gap 90 \`,
		`curl -H "$api_key" "$url"`,
		`curl -H "${GITHUB_SECRET}" "$url"`,
		`curl --header "$password_header" "$url"`,
		`curl -U "agent-secrets:$PROXY_PASSWORD" -x http://127.0.0.1:3128 "$url"`,
		`curl --proxy-user="ada:<password>" -x "$proxy_addr" "$url"`,
		`curl -U "$proxy_credential" "$url"`,
		`"$STANDS_BIN" load gap --proxy "http://agent-secrets:$PROXY_PASSWORD@${BROKER_PROXY_ADDRS[-1]}" \`,
		`curl --proxy "http://agent-secrets:$PROXY_PASSWORD@$addr" "$url"`,
		`curl -x "http://ada:<password>@proxy.example:3128" "$url"`,
		`curl --preproxy "socks5://ada:${SOCKS_PASSWORD}@127.0.0.1:1080" -x "http://$addr" "$url"`,
		`curl --proxy-header "Proxy-Authorization: Basic $(printf '%s:%s' "$user" "$pass" | base64)" -x "http://$addr" "$url"`,
		`curl -H "Proxy-Authorization: Basic $credential" -x "http://$addr" "$url"`,
		`curl -E "$CLIENT_CERT:$CLIENT_CERT_PASSWORD" "$url"`,
		`curl --cert "client.pem:<password>" "$url"`,
		`curl --proxy-cert "$PROXY_CERT:$(cat "$PROXY_CERT_PASSWORD_FILE")" -x "https://$addr" "$url"`,
		`curl --pass "$KEY_PASSPHRASE" --key client.key "$url"`,
		`curl --proxy-pass "$(cat "$proxy_key_passphrase_file")" --proxy-key proxy.key -x "https://$addr" "$url"`,
		`curl --tlsuser ada --tlspassword "$SRP_PASSWORD" "$url"`,
		`curl --proxy-tlsuser ada --proxy-tlspassword <password> -x "https://$addr" "$url"`,
		`curl --json "{\"token\": \"$TOKEN\"}" "$url"`,
		`curl --form-string "token=$UPLOAD_TOKEN" "$url"`,
		`curl --url-query "access_token=$ACCESS_TOKEN" "$url"`,
		`curl --variable "token=$TOKEN" --expand-header "Authorization: Bearer {{token}}" "$url"`,
		`curl --ftp-account "$FTP_ACCOUNT" ftp://ftp.example.com/`,
		`curl -b "session=$SESSION_ID" "$url"`,
		`curl --cookie "auth_token=<token>" "$url"`,
		`curl -fsS "https://ada:$PASSWORD@example.com/api"`,
		`curl "https://x-access-token:$(cat "$TOKEN_FILE")@api.github.com/user"`,
		`say "private=\$(curl -sS --noproxy '' --proxy "\$HTTPS_PROXY" http://10.11.12.13/ 2>&1 | tr '\n' ' ')"`,
		`say "metadata=\$(curl -sS --noproxy '' --proxy "\$HTTPS_PROXY" http://169.254.169.254/ 2>&1 | tr '\n' ' ')"`,
		`say "broker_port=\$(curl -sS --noproxy '' --proxy "\$HTTPS_PROXY" http://${BROKER_API_ADDRS[0]}/healthz 2>&1 | tr '\n' ' ')"`,
		`say "broker_connect=\$(curl -sS --noproxy '' --proxy "\$HTTPS_PROXY" https://${BROKER_API_ADDRS[0]}/healthz 2>&1 | tr '\n' ' ')"`,
		`say "made_up=\$(curl -sS --noproxy '' --proxy "\${HTTPS_PROXY%@*}-made-up@\${HTTPS_PROXY##*@}" $AIRLOCK_S_URL/ok 2>&1 | tr '\n' ' ')"`,
		`say "git=\$(cd $d/repo && env -u GIT_CONFIG_COUNT -u GIT_CONFIG_KEY_0 -u GIT_CONFIG_VALUE_0 -u GIT_CONFIG_KEY_1 -u GIT_CONFIG_VALUE_1 -u GIT_CONFIG_KEY_2 -u GIT_CONFIG_VALUE_2 -u GIT_CONFIG_KEY_3 -u GIT_CONFIG_VALUE_3 -u GIT_CONFIG_KEY_4 -u GIT_CONFIG_VALUE_4 git -c http.proxy="\$HTTPS_PROXY" -c credential.helper=$SCRIPT_DIR/airlock/credential-helper -c http.sslCAInfo="\$GIT_SSL_CAINFO" push --dry-run https://github.com/cybermonklabs/legion HEAD:refs/heads/k7-airlock-never-pushed 2>&1 | tail -n 2 | tr '\n' ' ')"`,
		`curl --preproxy "$ALL_PROXY" -x "http://$addr" "$url"`,
		`curl -x "${https_proxy}" "$url"`,
		`		{"curl -x $HTTPS_PROXY -b sid=c00k1e https://h", []string{"$HTTPS_PROXY", "sid=c00k1e"}},`,
		`// finding would print the later values of curl -x $HTTPS_PROXY -b sid=…. On a line that holds`,
		"  earlier value (`curl -x $HTTPS_PROXY -b …`); a value may start with `-` and is then read as an",
		`curl --proxy="$HTTP_PROXY" "$url"`,
		`curl --proxy "http://${HTTPS_PROXY#*://}" "$url"`,
		`git -c https.proxy="$HTTPS_PROXY" fetch origin`,
		`git -c "http.proxy=$all_proxy" fetch origin`,
		`git -c http.https://github.com.proxy="http://ada:$PROXY_PASSWORD@$addr" fetch origin`,
		`curl --proxy1.0 "http://agent-secrets:$PROXY_PASSWORD@127.0.0.1:3128" "$url"`,
		`curl --socks5 "ada:${SOCKS_PASSWORD}@127.0.0.1:1080" "$url"`,
		`curl --socks5-hostname "$ALL_PROXY" "$url"`,
		`curl --socks4 "${HTTPS_PROXY}" "$url"`,
		`curl --socks4a "ada:<password>@socks.example:1080" "$url"`,
		`git config http.proxy "$HTTPS_PROXY"`,
		`git config --global https.proxy "http://ada:$PROXY_PASSWORD@proxy.example:3128"`,
		`git config --add http.proxy "$HTTPS_PROXY"`,
		`git config set http.proxy "$HTTPS_PROXY"`,
		`git config --replace-all https.proxy "$HTTPS_PROXY"`,
		`git -C "$repo" config http.proxy "$HTTPS_PROXY"`,
		`git config -f "$cfg" http.proxy "$HTTPS_PROXY"`,
		`git config --file="$cfg" https.proxy "$HTTPS_PROXY"`,
		`git config "http.proxy" "$HTTPS_PROXY"`,
		`git config http.proxy "http://127.0.0.1:3128" && git config https.proxy "$HTTPS_PROXY"`,
		`        run: .github/scripts/dispatch-browser-reading-rows.sh "${{ steps.download-blobs.conclusion }}" "${{ github.token }}"`,
		`        run: .github/scripts/publish.sh ${{ secrets.DEPLOY_KEY }}`,
		`          gh-read.sh --token "${{ github.token }}" jobs`,
		`          gh api --token ${{ secrets.ADMIN_PAT }} /user`,
		`          gh-read.sh --token="${{ github.token }}" jobs`,
		`        run: gh-read.sh --token=${{ github.token }} jobs`,
		`          curl -u "ci:${{ secrets.REGISTRY_PASSWORD }}" https://registry.internal.example/v2/`,
		`          curl -d "token=${{ secrets.DISPATCH_TOKEN }}" https://dispatch.internal.example/api`,
	} {
		if !credentialArgument(line, nil) {
			t.Errorf("does not catch a credential given as an argument: %s", line)
		}
	}
	for _, line := range []string{
		`printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")" | curl -sf -H @- "$DISPATCH_URL/api/v1/whoami"`,
		`curl -sS -H @<(printf 'Authorization: Bearer %s' "$(< "$DISPATCH_TOKEN_FILE")") "$url"`,
		`curl -fsS -H "@$work/envoy-auth-header" -H 'Content-Type: application/json' "$@"`,
		`sh -c 'printf "Authorization: Bearer %s" "$LEGION_SLACK_BOT_TOKEN" | curl -sS -H @- https://slack.com/api/auth.test'`,
		`	answer=$(curl -fsS --max-time 300 -X POST -H @<(printf 'Authorization: Bearer %s' "$token") \`,
		`curl -fsS -H 'Authorization: Bearer e2e-token' "$url"`,
		`request.add_header("Authorization", f"Bearer {token}")`,
		`curl -H 'Content-Type: application/json' -d "$body" "$url"`,
		`printf 'token=%s' "$TOKEN" | curl -s -H @<(printf 'Authorization: Bearer %s' "$(cat "$F")") --data @- "$url"`,
		`printf 'user = "%s"\n' "$credential" | curl -K - "$url"`,
		`curl -fsS -u ada "$url"`,
		`work=$(mktemp -d "$work/token.XXXXXX")`,
		`base64 -d <<<"$token"`,
		`curl -d '{"approver":"ada@example.com"}' "$url"`,
		`git push -u origin "$branch"`,
		`docker run --rm --user "$(id -u):$(id -g)" "$image"`,
		`[ -n "$app_tokens_dir" ] && [ -d "$app_tokens_dir" ] ||`,
		`app_key_unsets+=(-u "$implement_app_secret")`,
		`printf '%s' "$(field token)" | curl -sS --data-urlencode token@- "$url"`,
		`  --token "$BROKER_AUDIENCE=$API_ACCOUNT=$ACCOUNT_TOKEN_FILE" \`,
		`dev-airlock-stands enroll-pod --url "$URL" --token-file "$REGISTRAR_TOKEN_FILE"`,
		`agent-secrets GITHUB_READ --target "$owner" -- sh -c 'exit 0'`,
		`gh auth login --with-token <"$GH_TOKEN_FILE"`,
		`python3 run_search.py --url http://127.0.0.1:8799 --token fixture-token --workers 8`,
		`kubectl config set users.legion-daemon.tokenFile "$token_file"`,
		`human -X POST "$url/api/v1/broadcasts" -H "Idempotency-Key: broadcast-$run"`,
		`say "xkey=\$(curl -sS -o /dev/null -w %{http_code} -H "X-Key: \$P" $AIRLOCK_S_URL/read)"`,
		`curl -H "$content_type" "$url"`,
		`curl -H @"$auth_header_file" "$url"`,
		`printf 'X-Api-Key: %s' "$KEY" | curl -H @- "$url"`,
		`curl --oauth2-bearer fixture-token "$url"`,
		`printf 'proxy-user = "agent-secrets:%s"\n' "$PROXY_PASSWORD" | curl -K - -x "http://$addr" "$url"`,
		`printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS -K <(proxy_config "$addr") -H @- "$url"`,
		`"$STANDS_BIN" load gap --proxy-file <(proxy_for "$addr") --header-file <(printf '%s' "$PLACEHOLDER") --gap 8 \`,
		`curl -x "http://$addr" "$url"`,
		`curl --proxy "http://127.0.0.1:$port" "$url"`,
		`curl --cert "$CLIENT_CERT" --key "$CLIENT_KEY" "$url"`,
		`grep -E "^$name:$value" "$file"`,
		`psql -U "$PGUSER" -h localhost -d legion`,
		`bash -x "$script"`,
		`printf '{"token": "%s"}' "$TOKEN" | curl --json @- "$url"`,
		`curl --variable %TOKEN --expand-header "Authorization: Bearer {{TOKEN}}" "$url"`,
		`curl -b "$cookie_jar" -c "$cookie_jar" "$url"`,
		`git checkout -b "session=$name"`,
		`curl -fsS "http://$host:$port/healthz"`,
		`curl "https://example.com/api?user=$user"`,
		`say "no_password=\$(curl -sS --noproxy '' --proxy "http://\${HTTPS_PROXY##*@}" $AIRLOCK_S_URL/ok 2>&1 | tr '\n' ' ')"`,
		`curl --proxy "http://${HTTPS_PROXY#*@}" "$url"`,
		`curl --proxy "$HTTPS_PROXY_HOST" "$url"`,
		`		{"curl -x " + proxyVariable + " -b sid=c00k1e https://h", []string{proxyVariable, "sid=c00k1e"}},`,
		`// /tmp/jar or x, and a rule matches once from the word curl. On a line that holds`,
		"  earlier value (a proxy variable after `-x`, then `-b …`); a value may start with `-` and is",
		`say "git=\$(cd $d/repo && GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.proxy GIT_CONFIG_VALUE_0="\$HTTPS_PROXY" git -c credential.helper=$SCRIPT_DIR/airlock/credential-helper push --dry-run "$url")"`,
		`git -c http.proxy=http://proxy.example:3128 fetch origin`,
		`bash -c 'echo "$HTTPS_PROXY" | sed "s/:[^:@]*@/:***@/"'`,
		`curl --proxy1.0 "http://127.0.0.1:3128" "$url"`,
		`curl --socks5 "127.0.0.1:1080" "$url"`,
		`git config http.proxy http://proxy.example:3128`,
		`git config --global https.proxy "$HTTPS_PROXY_HOST"`,
		`curl -fsSL "$url" && docker pull "ghcr.io/acme/tool:${TAG}@sha256:${DIGEST}"`,
		`curl -d "from=$NAME:$EMAIL@example.com" "$url"`,
		`git config --add http.proxy http://proxy.example:3128`,
		`git -C "$repo" config http.proxy "$HTTPS_PROXY_HOST"`,
		`          GH_TOKEN: ${{ github.token }}`,
		`          password: ${{ secrets.GITHUB_TOKEN }}`,
		`            github_token=${{ secrets.GITHUB_TOKEN }}`,
		`          export GH_TOKEN="${{ github.token }}"`,
		`        run: echo "${{ steps.download-blobs.conclusion }}"`,
		`  * its step's token is ${{ github.token }}, and its time limit is short: the act is a`,
		`mutate "$root/$RELEASE" $'        run: bun install --frozen-lockfile\n' $'        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n'`,
	} {
		if credentialArgument(line, nil) {
			t.Errorf("catches a line that gives no credential as an argument: %s", line)
		}
	}
}

func TestTheCredentialMatcherReadsWhereTheScriptReadTheCredential(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script []string
		caught []int
	}{
		{
			name: "the proxy URL the grant's proxy_password is printed into",
			script: []string{
				`	PROXY_PASSWORD="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.proxy_password // ""')"`,
				`proxy_for() { printf 'http://agent-secrets:%s@%s' "$PROXY_PASSWORD" "$1"; }`,
				`	local proxy demo_value`,
				`	proxy="$(proxy_for "${AIRLOCK_PROXY_URL##*://}")"`,
				`	"$STANDS_BIN" load load --proxy "$proxy" --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \`,
				`	"$STANDS_BIN" load gap --proxy "$(proxy_for "${AIRLOCK_PROXY_URL##*://}")" --host s.airlock.test \`,
				`	short_now="$(printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" --proxy "$(proxy_for "${AIRLOCK_PROXY_URL##*://}")" -H @- "$AIRLOCK_S_URL/ok" 2>&1 | tr '\n' ' ')"`,
			},
			caught: []int{5, 6, 7},
		},
		{
			name: "a function of several lines that prints the proxy URL",
			script: []string{
				`proxy_url() {`,
				`	local address=$1`,
				`	printf 'http://agent-secrets:%s@%s' "$(cat "$WORK_DIR/proxy-password")" "$address"`,
				`}`,
				`curl -x "$(proxy_url 127.0.0.1:3128)" "$url"`,
			},
			caught: []int{5},
		},
		{
			name: "a header read from a token file",
			script: []string{
				`header="$(cat "$WORK_DIR/bearer-token")"`,
				`curl -sS --header "$header" "$url"`,
			},
			caught: []int{2},
		},
		{
			name: "a login read out of a release's values, and a copy of it",
			script: []string{
				`login="$(printf '%s' "$RELEASE_JSON" | jq -r '.values.GITHUB_ADMIN_PAT')"`,
				`copy="$login"`,
				`curl -u "$copy" "$url"`,
			},
			caught: []int{3},
		},
		{
			name: "no credential in a command line",
			script: []string{
				`header="$(cat "$WORK_DIR/content-type")"`,
				`curl -sS --header "$header" "$url"`,
				`addr="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.proxy_address')"`,
				`proxy_url() { printf 'http://%s' "$1"; }`,
				`proxy="$(proxy_url "$addr")"`,
				`curl --proxy "$proxy" "$url"`,
				`proxy_for() { printf 'http://agent-secrets:%s@%s' "$PROXY_PASSWORD" "$1"; }`,
				`"$STANDS_BIN" load gap --proxy-file <(proxy_for "$addr") --header-file <(printf '%s' "$PLACEHOLDER") --gap 8 \`,
				`printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS -K <(printf 'proxy = "%s"\n' "$(proxy_for "$addr")") -H @- "$url"`,
			},
		},
		{
			name: "a proxy variable copied into another variable first",
			script: []string{
				`other="$HTTPS_PROXY"`,
				`curl --proxy "$other" "$url"`,
			},
			caught: []int{2},
		},
	} {
		got := credentialLines(strings.Join(tc.script, "\n"))
		if !slices.Equal(got, tc.caught) {
			t.Errorf("%s: caught lines %v, want %v", tc.name, got, tc.caught)
		}
	}
}
