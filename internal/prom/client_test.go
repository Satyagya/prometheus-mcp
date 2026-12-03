package prom

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fakeServer(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, Options{BearerToken: "secret", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewRejectsBadURL(t *testing.T) {
	for _, u := range []string{"localhost:9090", "ftp://x", "::"} {
		if _, err := New(u, Options{}); err == nil {
			t.Errorf("New(%q) = nil error, want error", u)
		}
	}
}

func TestQueryVector(t *testing.T) {
	c := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("auth header = %q", got)
		}
		if got := r.URL.Query().Get("query"); got != `up{job="api"}` {
			t.Errorf("query = %q", got)
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
			{"metric":{"job":"api","instance":"a:80"},"value":[1764756000.5,"1"]}]},
			"warnings":["partial data"]}`))
	})
	r, err := c.Query(context.Background(), `up{job="api"}`, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if r.ResultType != "vector" || len(r.Series) != 1 {
		t.Fatalf("got %+v", r)
	}
	s := r.Series[0]
	if s.Metric["instance"] != "a:80" || s.Value.Value != "1" {
		t.Errorf("series = %+v", s)
	}
	if want := time.Unix(1764756000, 5e8).UTC(); !s.Value.Time.Equal(want) {
		t.Errorf("time = %v, want %v", s.Value.Time, want)
	}
	if len(r.Warnings) != 1 {
		t.Errorf("warnings = %v", r.Warnings)
	}
}

func TestQueryScalar(t *testing.T) {
	c := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[1764756000,"42"]}}`))
	})
	r, err := c.Query(context.Background(), "42", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Scalar == nil || r.Scalar.Value != "42" {
		t.Errorf("scalar = %+v", r.Scalar)
	}
}

func TestPrometheusErrorIsReturned(t *testing.T) {
	c := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"parse error at char 5"}`))
	})
	_, err := c.Query(context.Background(), "up{", time.Time{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Type != "bad_data" {
		t.Fatalf("err = %v, want APIError bad_data", err)
	}
}

func TestNonJSONBody(t *testing.T) {
	c := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte("<html>bad gateway</html>"))
	})
	_, err := c.MetricNames(context.Background())
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v, want mention of HTTP 502", err)
	}
}

func TestResponseSizeCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"success","data":["` + strings.Repeat("x", 2000) + `"]}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, Options{MaxBody: 1000})
	_, err := c.MetricNames(context.Background())
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want size cap error", err)
	}
}

func TestOnlyAllowedPaths(t *testing.T) {
	called := false
	c := fakeServer(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	for _, p := range []string{"/api/v1/admin/tsdb/delete_series", "/api/v1/admin/tsdb/snapshot", "/-/quit", "/api/v1/write"} {
		_, err := c.get(context.Background(), p, nil, nil)
		if !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("get(%s) err = %v, want ErrPathNotAllowed", p, err)
		}
	}
	if called {
		t.Error("a blocked path reached the server")
	}
}

func TestQueryRangeParams(t *testing.T) {
	c := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("start") != "1000" || q.Get("end") != "4600" || q.Get("step") != "60" {
			t.Errorf("params = %v", q)
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[
			{"metric":{"job":"api"},"values":[[1000,"1"],[1060,"2"]]}]}}`))
	})
	r, err := c.QueryRange(context.Background(), "up", time.Unix(1000, 0), time.Unix(4600, 0), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Series) != 1 || len(r.Series[0].Values) != 2 {
		t.Fatalf("got %+v", r)
	}
}

func TestBasePathKept(t *testing.T) {
	// Prometheus behind a reverse proxy at /prometheus.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prometheus/api/v1/status/buildinfo" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Write([]byte(`{"status":"success","data":{"version":"3.5.0"}}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL+"/prometheus/", Options{})
	v, err := c.BuildInfo(context.Background())
	if err != nil || v != "3.5.0" {
		t.Fatalf("v=%q err=%v", v, err)
	}
}
