package repositories

import (
	"rimodeck/models"

	"gorm.io/gorm"
)

// PDF を削除・上書きしたとき、その PDF に付けたメモを消す(メモは画面の URL /assets/<ファイル名> で保存されている)
func DeleteNotesByPdf(userID, pdfName string) error {
	return db.Where("user_id = ? AND pdf_path = ?", userID, "/assets/"+pdfName).Delete(&models.Note{}).Error
}

// PDF の名前を変えたとき、その PDF に紐付いた質問・動画・ノートを新しい名前に付け替える。
// どれか1つでも失敗したら、全部元に戻す(トランザクション)。
func RenamePdfRefs(userID, oldName, newName string) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.Question{}).
			Where("user_id = ? AND pdf_name = ?", userID, oldName).
			Update("pdf_name", newName).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.PageVideo{}).
			Where("user_id = ? AND pdf_name = ?", userID, oldName).
			Update("pdf_name", newName).Error; err != nil {
			return err
		}
		// ノートは画面の URL (/assets/<ファイル名>) で保存されている
		return tx.Model(&models.Note{}).
			Where("user_id = ? AND pdf_path = ?", userID, "/assets/"+oldName).
			Update("pdf_path", "/assets/"+newName).Error
	})
}
