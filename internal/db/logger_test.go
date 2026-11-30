package db

import (
	"strings"
	"testing"
)

func TestSetupTablesAndLogStreamEvent(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	if err := SetupTables(db); err != nil {
		t.Fatalf("SetupTables failed: %v", err)
	}

	if err := LogStreamEvent(db, "test_event", "test message"); err != nil {
		t.Fatalf("LogStreamEvent failed: %v", err)
	}

	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM stream_logs WHERE event_type = ? AND message = ?", "test_event", "test message").Scan(&count); err != nil {
		t.Fatalf("query stream_logs failed: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 logged event, got %d", count)
	}
}

func TestLogStreamEvent_Error(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Without SetupTables, stream_logs table does not exist
	err := LogStreamEvent(db, "test_event", "test message")
	if err == nil {
		t.Fatal("expected an error when stream_logs table does not exist, got nil")
	}
	if !strings.Contains(err.Error(), "failed to log stream event:") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestSetupTables_Error(t *testing.T) {
	db := setupTestDB(t)
	_ = db.Close()

	err := SetupTables(db)
	if err == nil {
		t.Fatal("expected error on closed database, got nil")
	}
	if !strings.Contains(err.Error(), "failed to create stream_logs table:") {
		t.Errorf("unexpected error message: %v", err)
	}
}
