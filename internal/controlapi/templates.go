package controlapi

import (
	"net/http"
	"strings"

	"github.com/user/VLX_VisionBridge/internal/db"
)

type templateNameReq struct {
	Name string `json:"name"`
}

type templateListItem struct {
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at"`
	InDB      bool   `json:"in_db"`
	HasFile   bool   `json:"has_file"`
	FileName  string `json:"file_name,omitempty"`
}

func (s *Server) handleTemplatesList(w http.ResponseWriter, r *http.Request) {
	var metas []db.TemplateMeta
	if s.db != nil {
		var err error
		metas, err = db.ListTemplates(s.db)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	items := make([]templateListItem, 0, len(metas))
	seenFiles := make(map[string]bool)
	seenNames := make(map[string]bool)

	for _, m := range metas {
		hasFile, fileName := false, ""
		if s.pm != nil {
			hasFile, fileName = s.pm.HasTemplateFile(m.Name)
		}
		if hasFile && fileName != "" {
			seenFiles[strings.ToLower(fileName)] = true
		}
		seenNames[strings.ToLower(m.Name)] = true
		items = append(items, templateListItem{
			Name:      m.Name,
			UpdatedAt: m.UpdatedAt,
			InDB:      true,
			HasFile:   hasFile,
			FileName:  fileName,
		})
	}

	// Merge any valid .yaml/.yml template files present on disk that are not yet in the DB
	if s.pm != nil {
		for _, ft := range s.pm.ListFileTemplates() {
			if seenFiles[strings.ToLower(ft.FileName)] || seenNames[strings.ToLower(ft.Name)] {
				continue
			}
			seenNames[strings.ToLower(ft.Name)] = true
			items = append(items, templateListItem{
				Name:      ft.Name,
				UpdatedAt: ft.UpdatedAt,
				InDB:      false,
				HasFile:   true,
				FileName:  ft.FileName,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"templates": items})
}

// handleTemplateSave snapshots the current Z-layout and stores it under a name.
func (s *Server) handleTemplateSave(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database not configured"})
		return
	}
	name, ok := decodeTemplateName(w, r)
	if !ok {
		return
	}
	yamlBytes, err := s.pm.SnapshotChromiumYAML()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := db.SaveTemplate(s.db, name, string(yamlBytes)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleTemplateSaveFile exports a DB-stored template to a .yaml file in the
// VisionBridge configuration directory alongside visionbridge.settings.
func (s *Server) handleTemplateSaveFile(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database not configured"})
		return
	}
	name, ok := decodeTemplateName(w, r)
	if !ok {
		return
	}
	yamlStr, err := db.GetTemplate(s.db, name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	fileName, err := s.pm.SaveTemplateToFile(name, []byte(yamlStr))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "file_name": fileName})
}

// handleTemplateImportFile imports a file-only template from the VisionBridge
// configuration directory into the SQLite templates database.
func (s *Server) handleTemplateImportFile(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database not configured"})
		return
	}
	name, ok := decodeTemplateName(w, r)
	if !ok {
		return
	}
	data, err := s.pm.ReadTemplateFile(name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	logicalName := strings.TrimSuffix(strings.TrimSuffix(name, ".yaml"), ".yml")
	if err := db.SaveTemplate(s.db, logicalName, string(data)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleTemplateApply materializes a stored template (from DB or disk file) into the live settings file.
func (s *Server) handleTemplateApply(w http.ResponseWriter, r *http.Request) {
	name, ok := decodeTemplateName(w, r)
	if !ok {
		return
	}
	var templateBytes []byte
	var dbErr error
	if s.db != nil {
		var yamlStr string
		yamlStr, dbErr = db.GetTemplate(s.db, name)
		if dbErr == nil {
			templateBytes = []byte(yamlStr)
		}
	}
	if len(templateBytes) == 0 {
		if s.pm != nil {
			fileBytes, fileErr := s.pm.ReadTemplateFile(name)
			if fileErr != nil {
				errMsg := fileErr.Error()
				if dbErr != nil {
					errMsg = dbErr.Error()
				}
				writeJSON(w, http.StatusNotFound, map[string]string{"error": errMsg})
				return
			}
			templateBytes = fileBytes
		} else {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "template not found"})
			return
		}
	}
	if err := s.pm.ApplyChromiumTemplateYAML(templateBytes); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTemplateDelete(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database not configured"})
		return
	}
	name, ok := decodeTemplateName(w, r)
	if !ok {
		return
	}
	if err := db.DeleteTemplate(s.db, name); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// decodeTemplateName parses and validates the {name} body for POST endpoints.
func decodeTemplateName(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return "", false
	}
	var req templateNameReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return "", false
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name must be 1-128 characters"})
		return "", false
	}
	return name, true
}
