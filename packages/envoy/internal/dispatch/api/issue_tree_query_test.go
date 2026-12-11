package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTreeFrameQueryUsesDeclaredNumericBoolean(t *testing.T) {
	t.Parallel()
	type frameQuery struct {
		Frame    *bool `query:"frame" bool:"numeric"`
		Ordinary bool  `query:"ordinary"`
	}
	row := madeUpRow()
	row.Versions = onlyV2
	row.Query = frameQuery{}
	route := mountRow(row)[0]
	for _, test := range []struct {
		query string
		frame *bool
	}{
		{"", nil},
		{"?frame=1", new(true)},
		{"?frame=0", new(false)},
		{"?frame=true", new(true)},
		{"?frame=false", new(false)},
	} {
		t.Run("frame/"+test.query, func(t *testing.T) {
			r, err := decodeV2Request(httptest.NewRequest(http.MethodGet, "/api/v2/widgets"+test.query, nil), route)
			if err != nil {
				t.Fatal(err)
			}
			got := v2Query[frameQuery](r)
			if !reflect.DeepEqual(got.Frame, test.frame) {
				t.Errorf("normalized bool %v, want %v", got.Frame, test.frame)
			}
		})
	}
	for _, bad := range []struct{ query, name string }{
		{"?frame=", "frame"},
		{"?frame=2", "frame"},
		{"?frame=TRUE", "frame"},
		{"?frame=yes", "frame"},
		{"?frame=1&frame=1", "frame"},
		{"?ordinary=1", "ordinary"},
		{"?ordinary=0", "ordinary"},
	} {
		assertQueryRefused(t, route, "/api/v2/widgets"+bad.query, apicode.InvalidQuery, bad.name)
	}
	if _, err := decodeV2Request(httptest.NewRequest(http.MethodGet, "/api/v2/widgets?ordinary=true", nil), route); err != nil {
		t.Errorf("ordinary boolean changed: %v", err)
	}
	for _, query := range []any{
		struct {
			Frame string `query:"frame" bool:"numeric"`
		}{},
		struct {
			Frame bool `query:"frame" bool:"unknown"`
		}{},
	} {
		if _, err := compileV2Query(query); err == nil {
			t.Errorf("invalid numeric boolean declaration accepted: %T", query)
		}
	}
}

func TestTreePagingIsAnExplicitShapeDeclaration(t *testing.T) {
	t.Parallel()
	var listRule shapeRule
	for _, rule := range shapeRules() {
		if rule.name == "list-envelope" {
			listRule = rule
		}
	}
	if listRule.faults == nil {
		t.Fatal("list-envelope rule missing")
	}
	row := madeUpRow()
	row.Versions = onlyV2
	row.Pattern = "/widgets/{id}/tree"
	row.Resource = "tree"
	row.Kind = kindReport
	row.List = listBounds{}
	row.Query = struct {
		Cursor *string `query:"cursor"`
	}{}
	row.Shape.Response = model.IssueTreeRead{}
	unmarked := mountRow(row)[0]
	if len(listRule.faults(unmarked, shapeTable{})) == 0 {
		t.Error("control: undeclared cursor paging must still fail")
	}
	row.TreePaging = true
	if faults := listRule.faults(mountRow(row)[0], shapeTable{}); len(faults) != 0 {
		t.Errorf("declared tree paging: %v", faults)
	}
	row.Shape.Response = struct {
		Items []string `json:"items"`
	}{}
	if len(listRule.faults(mountRow(row)[0], shapeTable{})) == 0 {
		t.Error("control: marking a non-tree shape must not authorize cursor paging")
	}
}
