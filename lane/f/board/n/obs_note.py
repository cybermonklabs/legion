import pathlib,urllib.parse
R=pathlib.Path('/legion/scratch/tmp/i10462/c-obs/packages/envoy/internal/dispatch')
def sub(p,pairs):
    p=R/p; s=p.read_text()
    for a,b in pairs:
        assert s.count(a)==1,(str(p),s.count(a),a[:90])
        s=s.replace(a,b)
    p.write_text(s)
n=urllib.parse.quote('GET /api/v2/projects/{key}/legion/observations',safe='')
(R/'routes/v2/ended'/n).write_text('GET /api/v2/issues/{key}/steps\nAn issue whose work ended by 21 November 2026 can have no steps.\n')
sub('routes/api_v2_ended.go',[
('// EndedV2Routes maps each route of v2/ended, as "METHOD /api/v2/...", to the line of its file.\n',
 '// EndedV2Routes maps each route of v2/ended, as "METHOD /api/v2/...", to the text of its file: the line\n// that names its successor and, where the file has one, the line under it that says what the successor lacks.\n'),
('''		line, err := fs.ReadFile(files, name)
''','''		text, err := fs.ReadFile(files, name)
'''),
('ended[route] = strings.TrimSpace(string(line))','ended[route] = strings.TrimSpace(string(text))'),
('''func endedV2Refusal(call, successor string) (message, hint string) {
	noLonger''','''func endedV2Refusal(call, text string) (message, hint string) {
	successor, lacks, _ := strings.Cut(text, "\\n")
	if lacks != "" {
		lacks += " "
	}
	noLonger'''),
('''	return noLonger + ". Use " + successor + " in its place. " +
''','''	return noLonger + ". Use " + successor + " in its place. " + lacks +
'''),
])
sub('routes/v2/ended/README.md',[
('Its one line says what took the route\'s place, in one of these forms:','Its first line says what took the route\'s place, in one of these forms:'),
('- `none`: no route.\n\nA request at an ended route gets `410 API_ROUTE_ENDED`, whose text names what the line names.\nA test refuses a file for a route that Dispatch still serves, and a line that names a route it does not serve.\n',
 '- `none`: no route.\n\nA file that names a route to use can have a second line: one sentence on what the ended route answered and the other does not.\n\nA request at an ended route gets `410 API_ROUTE_ENDED`, whose text names what the first line names and repeats the second.\nA test refuses a file for a route that Dispatch still serves, a first line that names a route it does not serve, and a second line that is no sentence or that no caller would read.\n'),
])
sub('routes/api_v2_ended_test.go',[
('		"GET /api/v2/widget-words":          NoSuccessor,\n','		"GET /api/v2/widgets/{id}/shades":   "GET /api/v2/paints?widget={id}\\nA paint of last year has no shade.",\n		"GET /api/v2/widget-words":          NoSuccessor,\n'),
('		{"a route with several successors",','		{"a route whose successor lacks something", http.MethodGet, "/api/v2/widgets/7/shades",\n			". Use GET /api/v2/paints?widget={id} in its place. A paint of last year has no shade. If you typed this path ", "GET /api/v2/paints?widget={id}", true},\n		{"a route with several successors",'),
])
sub('api/tests/routes/api_v2_ended_test.go',[
('	programsAddress = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /api/internal/[^ ?]+$`)\n','	programsAddress = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /api/internal/[^ ?]+$`)\n	oneSentence     = regexp.MustCompile(`^[A-Z][^.\\n]*\\.$`)\n'),
('		{"GET /api/v2/paint", "for programs: GET /api/internal/paints", ""},\n','''		{"GET /api/v2/paint", "GET /api/v2/paints\\nA paint of last year has no shade", `GET /api/v2/paint says "A paint of last year has no shade", which is not one sentence`},
		{"GET /api/v2/paint", "GET /api/v2/paints\\nA paint has no shade.\\nIt has no name.", `GET /api/v2/paint says "A paint has no shade.\\nIt has no name.", which is not one sentence`},
		{"GET /api/v2/paint", "none\\nA paint of last year has no shade.", `GET /api/v2/paint says "A paint of last year has no shade.", and names no route that a caller can use`},
		{"GET /api/v2/paint", "for programs: GET /api/internal/paints\\nA paint of last year has no shade.", `GET /api/v2/paint says "A paint of last year has no shade.", and names no route that a caller can use`},
		{"GET /api/v2/paint", "GET /api/v2/paints\\nA paint of last year has no shade.", ""},
		{"GET /api/v2/paint", "for programs: GET /api/internal/paints", ""},
'''),
('''		line := ended[route]
		if line == routes.NoSuccessor {
			continue
		}
		if address, forPrograms := strings.CutPrefix(line, routes.ForPrograms); forPrograms {
''','''		line, lacks, says := strings.Cut(ended[route], "\\n")
		address, forPrograms := strings.CutPrefix(line, routes.ForPrograms)
		if says && !oneSentence.MatchString(lacks) {
			fault("%s says %q, which is not one sentence", route, lacks)
		}
		if says && (forPrograms || line == routes.NoSuccessor) {
			fault("%s says %q, and names no route that a caller can use", route, lacks)
		}
		if line == routes.NoSuccessor {
			continue
		}
		if forPrograms {
'''),
('whose one line names the route that took its place, or none','whose first line names the route that took its place, or none'),
])
