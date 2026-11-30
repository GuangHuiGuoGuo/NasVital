package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	webui "emmcguard/web"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(Config{
		Listen:       ":0",
		DataDir:      t.TempDir(),
		ScanInterval: time.Minute,
		Retain:       30 * 24 * time.Hour,
		MinGap:       time.Hour,
		WebFS:        webui.Files,
		Version:      "test",
		Demo:         true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return s
}

func TestHandleEventsRecentAllAndScan(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/events/recent?device=all&limit=10", nil)
	rec := httptest.NewRecorder()
	s.handleEventsRecent(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("events status = %d", rec.Code)
	}
	var payload struct {
		Device string        `json:"device"`
		Events []recentEvent `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	if payload.Device != "all" || len(payload.Events) == 0 {
		t.Fatalf("unexpected events payload: %+v", payload)
	}

	scanReq := httptest.NewRequest(http.MethodPost, "/api/scan", nil)
	scanRec := httptest.NewRecorder()
	s.handleScan(scanRec, scanReq)
	if scanRec.Code != http.StatusOK {
		t.Fatalf("scan status = %d", scanRec.Code)
	}
	var hResp healthResponse
	if err := json.Unmarshal(scanRec.Body.Bytes(), &hResp); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if len(hResp.Devices) != 2 || hResp.Overall != "crit" {
		t.Fatalf("unexpected health response: %+v", hResp)
	}

	histReq := httptest.NewRequest(http.MethodGet, "/api/history?device="+url.QueryEscape("mmcblk1（演示数据）")+"&days=7", nil)
	histRec := httptest.NewRecorder()
	s.handleHistory(histRec, histReq)
	if histRec.Code != http.StatusOK {
		t.Fatalf("history status = %d", histRec.Code)
	}
	var histPayload struct {
		Samples []json.RawMessage `json:"samples"`
	}
	if err := json.Unmarshal(histRec.Body.Bytes(), &histPayload); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(histPayload.Samples) < 6 {
		t.Fatalf("expected >= 6 daily samples for days=7, got %d", len(histPayload.Samples))
	}
}

func TestHandleConsentPersistence(t *testing.T) {
	s := newTestServer(t)

	get1 := httptest.NewRequest(http.MethodGet, "/api/consent", nil)
	rec1 := httptest.NewRecorder()
	s.handleConsent(rec1, get1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("get1 status = %d", rec1.Code)
	}
	var st1 consentState
	if err := json.Unmarshal(rec1.Body.Bytes(), &st1); err != nil {
		t.Fatalf("decode st1: %v", err)
	}
	if st1.Accepted {
		t.Fatalf("expected initial consent accepted=false")
	}

	postReq := httptest.NewRequest(http.MethodPost, "/api/consent", nil)
	postRec := httptest.NewRecorder()
	s.handleConsent(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("post status = %d", postRec.Code)
	}

	get2 := httptest.NewRequest(http.MethodGet, "/api/consent", nil)
	rec2 := httptest.NewRecorder()
	s.handleConsent(rec2, get2)
	var st2 consentState
	if err := json.Unmarshal(rec2.Body.Bytes(), &st2); err != nil {
		t.Fatalf("decode st2: %v", err)
	}
	if !st2.Accepted || st2.AcceptedAt == "" {
		t.Fatalf("expected persisted consent accepted=true, got %+v", st2)
	}
}

func TestHandleSystemDemoPayload(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/system", nil)
	rec := httptest.NewRecorder()
	s.handleSystem(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("system status = %d", rec.Code)
	}

	var payload struct {
		UptimeSeconds int64 `json:"uptime_seconds"`
		CPU           struct {
			Cores         int     `json:"cores"`
			IOWaitPercent float64 `json:"iowait_percent"`
			Load1         float64 `json:"load_1"`
			Available     bool    `json:"available"`
		} `json:"cpu"`
		Network struct {
			Available bool `json:"available"`
		} `json:"network"`
		Disks  []json.RawMessage `json:"disks"`
		Series []json.RawMessage `json:"series"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode system payload: %v", err)
	}
	if !payload.CPU.Available || payload.CPU.Cores <= 0 || payload.UptimeSeconds <= 0 {
		t.Fatalf("unexpected CPU/uptime payload: %+v", payload)
	}
	if !payload.Network.Available || len(payload.Disks) < 3 || len(payload.Series) < 60 {
		t.Fatalf("expected network, >=3 disks, >=60 series points, got disks=%d series=%d", len(payload.Disks), len(payload.Series))
	}
}
