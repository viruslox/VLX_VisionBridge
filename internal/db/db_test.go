package db

import (
	"strings"
	"testing"
)

func TestInitDB_Success(t *testing.T) {
	db, err := InitDB(":memory:")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if db == nil {
		t.Fatal("expected db connection, got nil")
	}
	defer db.Close()
}

func TestInitDB_OpenError(t *testing.T) {
	originalDriver := driverName
	driverName = "invalid_driver"
	defer func() { driverName = originalDriver }()

	db, err := InitDB("some_dsn")
	if err == nil {
		t.Error("expected error, got nil")
	}
	if db != nil {
		t.Error("expected db to be nil on error")
	}
	if err != nil && !strings.Contains(err.Error(), "failed to open database") {
		t.Errorf("expected error to contain 'failed to open database', got: %v", err)
	}
}
