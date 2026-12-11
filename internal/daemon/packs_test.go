package daemon

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/blaineam/enter-space-light/internal/license"
	"github.com/blaineam/enter-space-light/internal/packs/fakeremote"
)

var tm = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

type packsRig struct {
	d    *Daemon
	mux  *http.ServeMux
	priv ed25519.PrivateKey
	r    *fakeremote.Remote
}

func newPacksRig(t *testing.T) *packsRig {
	t.Helper()
	d, priv := licenseDaemon(t)
	r := fakeremote.New()
	d.rc = r
	mux := http.NewServeMux()
	d.registerPacks(mux)
	t.Cleanup(func() { d.insp.Stop(); d.dop.Stop() })
	return &packsRig{d, mux, priv, r}
}

func (p *packsRig) do(method, url, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	p.mux.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
	return rec
}

func (p *packsRig) unlock(t *testing.T, f ...license.Feature) {
	t.Helper()
	tok, err := license.Sign(p.priv, license.Claims{ID: "o", Features: f})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.d.lic.Activate(tok); err != nil {
		t.Fatal(err)
	}
}

func TestPaidRoutesAnswer402WithoutThePack(t *testing.T) {
	p := newPacksRig(t)
	routes := []struct{ method, url, body, feature string }{
		{"POST", "/api/inspector/scan", `{"fs":"r:"}`, "inspector"},
		{"GET", "/api/inspector/state", "", "inspector"},
		{"POST", "/api/inspector/stop", "", "inspector"},
		{"GET", "/api/inspector/level", "", "inspector"},
		{"POST", "/api/inspector/delete", `{"items":[]}`, "inspector"},
		{"POST", "/api/doppel/scan", `{"fs":"r:"}`, "doppel"},
		{"GET", "/api/doppel/state", "", "doppel"},
		{"POST", "/api/doppel/stop", "", "doppel"},
		{"GET", "/api/doppel/groups", "", "doppel"},
		{"POST", "/api/doppel/delete", `{"paths":["a"]}`, "doppel"},
	}
	check := func(wrongPack bool) {
		for _, rt := range routes {
			rec := p.do(rt.method, rt.url, rt.body)
			if rec.Code != http.StatusPaymentRequired {
				t.Errorf("%s %s = %d without the pack", rt.method, rt.url, rec.Code)
				continue
			}
			var out map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			if out["feature"] != rt.feature || out["buyUrl"] != license.BuyURL || out["error"] == "" {
				t.Errorf("%s %s 402 body %v", rt.method, rt.url, out)
			}
		}
	}
	check(false)
	// Another pack does not open these.
	p.unlock(t, license.FeatureMusic)
	check(true)
	if p.r.Called("operations/list") != 0 {
		t.Error("a locked route reached the storage")
	}
}

func TestInspectorEndpoints(t *testing.T) {
	p := newPacksRig(t)
	p.unlock(t, license.FeatureInspector)
	p.r.Put("movies/big.mkv", make([]byte, 5000), tm, "")
	p.r.Put("docs/a.txt", make([]byte, 300), tm, "")

	for _, bad := range []string{`{}`, `{"fs":"r:","path":"../x"}`, `{"fs":"r:","extra":1}`, `nope`} {
		if rec := p.do("POST", "/api/inspector/scan", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("scan %s = %d", bad, rec.Code)
		}
	}
	if rec := p.do("GET", "/api/inspector/level", ""); rec.Code != http.StatusNotFound {
		t.Errorf("level before scan = %d", rec.Code)
	}
	if rec := p.do("POST", "/api/inspector/delete", `{"items":[{"path":"docs","isDir":true}]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("delete before scan = %d", rec.Code)
	}
	if rec := p.do("POST", "/api/inspector/scan", `{"fs":"r:","path":""}`); rec.Code != http.StatusOK {
		t.Fatalf("scan = %d %s", rec.Code, rec.Body)
	}
	p.d.insp.Wait()
	var st struct {
		Done  bool
		Bytes int64
	}
	_ = json.Unmarshal(p.do("GET", "/api/inspector/state", "").Body.Bytes(), &st)
	if !st.Done || st.Bytes != 5300 {
		t.Fatalf("state %+v", st)
	}
	var lv struct {
		Bytes int64
		Rows  []struct {
			Name string
			Path string
		}
	}
	rec := p.do("GET", "/api/inspector/level?limit=5000", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &lv)
	if rec.Code != 200 || lv.Bytes != 5300 || lv.Rows[0].Name != "movies" {
		t.Fatalf("level %d %s", rec.Code, rec.Body)
	}
	if rec := p.do("POST", "/api/inspector/stop", ""); rec.Code != 200 {
		t.Errorf("stop = %d", rec.Code)
	}

	for _, bad := range []string{`{"items":[]}`, `{"items":[{"path":""}]}`, `{"items":[{"path":"../etc","isDir":true}]}`, `{"items":[{"path":"a/../../b"}]}`, `{"items":[{"path":"x"}],"z":1}`} {
		if rec := p.do("POST", "/api/inspector/delete", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("delete %s = %d", bad, rec.Code)
		}
	}
	if !p.r.Has("docs/a.txt") || !p.r.Has("movies/big.mkv") {
		t.Fatal("a refused delete removed files")
	}
	rec = p.do("POST", "/api/inspector/delete", `{"items":[{"path":"movies","isDir":true},{"path":"docs/a.txt"}]}`)
	var freed map[string]int64
	_ = json.Unmarshal(rec.Body.Bytes(), &freed)
	if rec.Code != 200 || freed["freed"] != 5300 || p.r.Has("movies/big.mkv") || p.r.Has("docs/a.txt") {
		t.Fatalf("delete %d %s", rec.Code, rec.Body)
	}
	if rec := p.do("POST", "/api/inspector/delete", `{"items":[{"path":"docs/ghost.txt"}]}`); rec.Code != http.StatusBadGateway {
		t.Errorf("storage failure = %d", rec.Code)
	}
}

func TestDoppelEndpoints(t *testing.T) {
	t.Setenv("ESL_HOME", t.TempDir())
	p := newPacksRig(t)
	p.unlock(t, license.FeatureDoppel)
	p.r.Put("a/1.bin", []byte("dup-dup"), tm, "h")
	p.r.Put("a/2.bin", []byte("dup-dup"), tm.Add(time.Hour), "h")
	p.r.Put("a/3.bin", []byte("solo"), tm, "s")

	for _, bad := range []string{`{}`, `{"fs":"r:","path":"../x"}`, `{`} {
		if rec := p.do("POST", "/api/doppel/scan", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("scan %s = %d", bad, rec.Code)
		}
	}
	if rec := p.do("POST", "/api/doppel/scan", `{"fs":"r:","visual":true}`); rec.Code != 200 {
		t.Fatalf("scan %d %s", rec.Code, rec.Body)
	}
	p.d.dop.Wait()
	var res struct {
		State struct {
			Done   bool
			Groups int
			Wasted int64
		}
		Groups []struct {
			Kind  string
			Files []struct {
				Path string
				Keep bool
			}
		}
	}
	rec := p.do("GET", "/api/doppel/groups?keep=newest", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != 200 || !res.State.Done || len(res.Groups) != 1 || res.Groups[0].Kind != "exact" || res.State.Wasted != 7 {
		t.Fatalf("groups %d %s", rec.Code, rec.Body)
	}
	for _, f := range res.Groups[0].Files {
		if f.Keep != (f.Path == "a/2.bin") {
			t.Errorf("newest rule kept %+v", f)
		}
	}
	if rec := p.do("GET", "/api/doppel/groups?keep=bogus", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad rule = %d", rec.Code)
	}
	if rec := p.do("GET", "/api/doppel/state", ""); rec.Code != 200 {
		t.Errorf("state = %d", rec.Code)
	}
	if rec := p.do("POST", "/api/doppel/stop", ""); rec.Code != 200 {
		t.Errorf("stop = %d", rec.Code)
	}

	for body, want := range map[string]int{
		`{"paths":[]}`:                      http.StatusConflict,
		`{"paths":["a/3.bin"]}`:             http.StatusConflict, // not a duplicate
		`{"paths":["a/1.bin","a/2.bin"]}`:   http.StatusConflict, // every copy
		`{"paths":["a/1.bin"],"unknown":1}`: http.StatusBadRequest,
	} {
		if rec := p.do("POST", "/api/doppel/delete", body); rec.Code != want {
			t.Errorf("delete %s = %d, want %d", body, rec.Code, want)
		}
	}
	if !p.r.Has("a/1.bin") || !p.r.Has("a/2.bin") || !p.r.Has("a/3.bin") {
		t.Fatal("a refused delete removed files")
	}
	rec = p.do("POST", "/api/doppel/delete", `{"paths":["a/1.bin"]}`)
	if rec.Code != 200 || p.r.Has("a/1.bin") || !p.r.Has("a/2.bin") || !strings.Contains(rec.Body.String(), `"freed": 7`) {
		t.Fatalf("delete %d %s", rec.Code, rec.Body)
	}
}
